// Package oauth lets remote MCP clients, such as claude.ai or ChatGPT
// connectors, connect to /mcp with OAuth 2.1: they register themselves
// (RFC 7591), send the person to /oauth/authorize with PKCE, and the owner
// approves on Telegram, through the owner bot, which of the accesses the
// configuration offers the client gets. The tokens issued stand for that
// access; they are kept only as hashes.
//
// The tokens a client gets from one consent are a family: each refresh stays
// in it. A family is bound to the access as it was when the owner agreed, by
// the access's own credential and the digest of what it allowed. When either
// changes the family ends, and the client has to ask again.
package oauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Token lifetimes.
const (
	AccessLife  = time.Hour
	RefreshLife = 30 * 24 * time.Hour
	askLife     = 5 * time.Minute
	codeLife    = time.Minute
	maxClients  = 50
)

// Asker puts a request in front of the owner, with a button for each choice.
// The one that the owner presses comes back through Decide.
type Asker func(ctx context.Context, r Request, choices []app.Choice) error

// Request is a client's wait for the owner.
type Request struct {
	ID          string
	ClientID    string
	ClientName  string
	RedirectURI string
	Challenge   string
	State       string
	Access      string // chosen by the owner
	Status      string // waiting, approved, denied, used
	Code        string // hash of the code, once approved
	Expires     time.Time
	bound       binding // once approved
}

// binding is a family and what it is bound to.
type binding struct {
	family     string
	credential string // of the access itself
	digest     string // of what the access allowed
}

// Server serves the OAuth endpoints and resolves the tokens it issued.
type Server struct {
	DB     *sqlite.DB
	Issuer string // the public base URL, without a trailing slash
	// Accesses are those a client may be given, as they are configured now,
	// all of one tenant.
	Accesses func() []app.Principal
	Ask      Asker
	Now      func() time.Time
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func random(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func hash(v string) string {
	sum := sha256.Sum256([]byte(v))
	return hex.EncodeToString(sum[:])
}

// Prefix starts every token this server issues.
const Prefix = "gmxo_"

// Credential starts the credential of a client that connected here. The
// name of its token family follows.
const Credential = "o:"

// holder is who a family stands for. A family whose access is gone or
// changed ends here for good, so that it does not come back with an old
// configuration. One whose access has expired only waits: an access that is
// prolonged allows nothing new.
func (s *Server) holder(ctx context.Context, b binding) (app.Principal, error) {
	if b.family == "" || b.credential == "" {
		return app.Principal{}, app.ErrUnknownToken // issued before families were kept
	}
	for _, p := range s.Accesses() {
		if p.Credential != b.credential || app.GrantDigest(p.Grant) != b.digest {
			continue
		}
		if !p.Expires.IsZero() && !s.now().Before(p.Expires) {
			return app.Principal{}, &app.ExpiredError{At: p.Expires}
		}
		p.Credential = Credential + b.family
		return p, nil
	}
	if err := s.end(context.WithoutCancel(ctx), b.family); err != nil {
		return app.Principal{}, fmt.Errorf("oauth: end a client's tokens: %w", err)
	}
	return app.Principal{}, app.ErrUnknownToken
}

// end revokes a family: its tokens, and the consent it starts from if that was
// not collected yet.
func (s *Server) end(ctx context.Context, family string) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, q := range []string{`UPDATE oauth_token SET revoked = 1 WHERE family = ?`, `UPDATE oauth_request SET status = 'used' WHERE family = ?`} {
		if _, err := tx.ExecContext(ctx, q, family); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// EndChanged ends, for good, every client whose access is no longer offered
// as it was when the owner agreed. Run it before serving: a client that is
// idle while the configuration is another one would come back with the old
// one. It fails when it cannot look at all of them.
func (s *Server) EndChanged(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT family, access_credential, grant_digest FROM oauth_token WHERE revoked = 0 AND expires > ? AND family <> ''
		UNION SELECT family, access_credential, grant_digest FROM oauth_request WHERE status IN ('approved', 'coded') AND family <> ''`, s.now().Unix())
	if err != nil {
		return err
	}
	defer rows.Close()
	var all []binding
	for rows.Next() {
		var b binding
		if err := rows.Scan(&b.family, &b.credential, &b.digest); err != nil {
			return err
		}
		all = append(all, b)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, b := range all {
		var expired *app.ExpiredError
		if _, err := s.holder(ctx, b); err != nil && !errors.Is(err, app.ErrUnknownToken) && !errors.As(err, &expired) {
			return err
		}
	}
	return nil
}

// Authenticate says who holds a token issued here. Its errors are those of
// app.Authority.
func (s *Server) Authenticate(ctx context.Context, token string) (app.Principal, error) {
	var b binding
	var expires int64
	err := s.DB.QueryRowContext(ctx, `SELECT family, access_credential, grant_digest, expires FROM oauth_token
		WHERE hash = ? AND kind = 'access' AND revoked = 0 AND expires > ?`, hash(token), s.now().Unix()).Scan(&b.family, &b.credential, &b.digest, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return app.Principal{}, app.ErrUnknownToken
	}
	if err != nil {
		return app.Principal{}, err
	}
	p, err := s.holder(ctx, b)
	if err != nil {
		return app.Principal{}, err
	}
	if until := time.Unix(expires, 0); p.Expires.IsZero() || until.Before(p.Expires) {
		p.Expires = until
	}
	return p, nil
}

// Current is what a client may do now, by its credential. Once it was
// revoked, its refresh token ran out, or its access changed, that is
// app.ErrUnknownToken. Its errors are those of app.Authority.
func (s *Server) Current(ctx context.Context, tenant, credential string) (app.Grant, error) {
	family, ok := strings.CutPrefix(credential, Credential)
	if !ok || family == "" {
		return app.Grant{}, app.ErrUnknownToken
	}
	b := binding{family: family}
	err := s.DB.QueryRowContext(ctx, `SELECT access_credential, grant_digest FROM oauth_token
		WHERE family = ? AND kind = 'refresh' AND revoked = 0 AND expires > ?`, family, s.now().Unix()).Scan(&b.credential, &b.digest)
	if errors.Is(err, sql.ErrNoRows) {
		return app.Grant{}, app.ErrUnknownToken
	}
	if err != nil {
		return app.Grant{}, err
	}
	p, err := s.holder(ctx, b)
	if err != nil {
		return app.Grant{}, err
	}
	if p.Tenant != tenant {
		return app.Grant{}, app.ErrUnknownToken
	}
	return p.Grant, nil
}

// Handler serves the metadata, registration, authorization and token
// endpoints.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", s.resourceMeta)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", s.resourceMeta)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", s.serverMeta)
	mux.HandleFunc("POST /oauth/register", s.register)
	mux.HandleFunc("GET /oauth/authorize", s.authorize)
	mux.HandleFunc("GET /oauth/authorize/status", s.status)
	mux.HandleFunc("POST /oauth/token", s.token)
	return mux
}

// ResourceMetadata is the URL a 401 from /mcp points clients to.
func (s *Server) ResourceMetadata() string { return s.Issuer + "/.well-known/oauth-protected-resource" }

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func oauthError(w http.ResponseWriter, code int, kind, desc string) {
	writeJSON(w, code, map[string]string{"error": kind, "error_description": desc})
}

func (s *Server) resourceMeta(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{"resource": s.Issuer + "/mcp", "authorization_servers": []string{s.Issuer},
		"bearer_methods_supported": []string{"header"}, "resource_name": "Gramux"})
}

func (s *Server) serverMeta(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, 200, map[string]any{
		"issuer": s.Issuer, "authorization_endpoint": s.Issuer + "/oauth/authorize", "token_endpoint": s.Issuer + "/oauth/token",
		"registration_endpoint": s.Issuer + "/oauth/register", "response_types_supported": []string{"code"},
		"grant_types_supported": []string{"authorization_code", "refresh_token"}, "code_challenge_methods_supported": []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
	})
}

// redirectOK allows https, and http to this machine.
func redirectOK(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	host := u.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(&in); err != nil {
		oauthError(w, 400, "invalid_client_metadata", "the body is not JSON client metadata")
		return
	}
	if len(in.RedirectURIs) == 0 || len(in.RedirectURIs) > 5 {
		oauthError(w, 400, "invalid_redirect_uri", "give one to five redirect_uris")
		return
	}
	for _, u := range in.RedirectURIs {
		if !redirectOK(u) {
			oauthError(w, 400, "invalid_redirect_uri", "a redirect_uri must be https, or http to this machine")
			return
		}
	}
	name := strings.TrimSpace(in.ClientName)
	if name == "" {
		name = "an unnamed client"
	}
	if r := []rune(name); len(r) > 80 {
		name = string(r[:80])
	}
	var n int
	_ = s.DB.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM oauth_client`).Scan(&n)
	if n >= maxClients {
		oauthError(w, 400, "invalid_client_metadata", "too many clients are registered; the owner can remove some with gramux oauth revoke")
		return
	}
	id := "gmxc_" + random(16)
	uris, _ := json.Marshal(in.RedirectURIs)
	now := s.now()
	if _, err := s.DB.ExecContext(r.Context(), `INSERT INTO oauth_client (id, name, redirect_uris, created) VALUES (?,?,?,?)`, id, name, string(uris), now.Unix()); err != nil {
		oauthError(w, 500, "server_error", "the client could not be stored")
		return
	}
	writeJSON(w, 201, map[string]any{"client_id": id, "client_id_issued_at": now.Unix(), "client_name": name, "redirect_uris": in.RedirectURIs,
		"token_endpoint_auth_method": "none", "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}})
}

// client looks up a registered client.
func (s *Server) client(ctx context.Context, id string) (name string, uris []string, ok bool) {
	var raw string
	if err := s.DB.QueryRowContext(ctx, `SELECT name, redirect_uris FROM oauth_client WHERE id = ?`, id).Scan(&name, &raw); err != nil {
		return "", nil, false
	}
	_ = json.Unmarshal([]byte(raw), &uris)
	return name, uris, true
}

var waitPage = template.Must(template.New("wait").Parse(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Gramux: approve on Telegram</title>
<body style="font-family:system-ui;max-width:32rem;margin:4rem auto;padding:0 1rem;line-height:1.5">
<h1 style="font-size:1.4rem">Approve on Telegram</h1>
<p><b>{{.Client}}</b> asks to connect to your Telegram through Gramux. Your bot has sent you a message: choose which access to give it there, or deny.</p>
<p id="s">Waiting for your answer… (up to five minutes)</p>
<script>
const id = {{.ID}};
async function look() {
  try {
    const r = await fetch("/oauth/authorize/status?id=" + encodeURIComponent(id), {cache: "no-store"});
    const v = await r.json();
    if (v.redirect) { location.replace(v.redirect); return; }
    if (v.status !== "waiting") { document.getElementById("s").textContent = "This request is " + v.status + ". You can close this page."; return; }
  } catch (e) {}
  setTimeout(look, 2000);
}
look();
</script>`))

func (s *Server) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	clientID, redirect := q.Get("client_id"), q.Get("redirect_uri")
	name, uris, ok := s.client(r.Context(), clientID)
	if !ok || !slices.Contains(uris, redirect) {
		// Without a known client and redirect, the error is shown here,
		// never sent to an address nobody registered.
		http.Error(w, "unknown client or redirect_uri", http.StatusBadRequest)
		return
	}
	back := func(kind, desc string) {
		u, _ := url.Parse(redirect)
		v := u.Query()
		v.Set("error", kind)
		v.Set("error_description", desc)
		if st := q.Get("state"); st != "" {
			v.Set("state", st)
		}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	}
	switch {
	case q.Get("response_type") != "code":
		back("unsupported_response_type", "only code")
		return
	case q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) < 43:
		back("invalid_request", "PKCE with S256 is required")
		return
	}
	offers := s.Accesses()
	if len(offers) == 0 {
		back("access_denied", "this instance offers no access to remote clients")
		return
	}
	req := Request{ID: random(12), ClientID: clientID, ClientName: name, RedirectURI: redirect,
		Challenge: q.Get("code_challenge"), State: q.Get("state"), Status: "waiting", Expires: s.now().Add(askLife)}
	choices, err := s.store(r.Context(), req, offers)
	if err != nil {
		back("server_error", "the request could not be stored")
		return
	}
	if s.Ask == nil {
		back("server_error", "no owner bot is running to ask the owner")
		return
	}
	if err := s.Ask(r.Context(), req, choices); err != nil {
		back("server_error", "the owner could not be asked on Telegram")
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; connect-src 'self'; style-src 'unsafe-inline'")
	_ = waitPage.Execute(w, map[string]string{"Client": name, "ID": req.ID})
}

// store keeps a request with a choice for each access that is offered, and one
// to deny. A choice is a button. Its id is random, so it stands for nothing but
// what is stored here: the access as it is now, which is what the owner sees.
func (s *Server) store(ctx context.Context, r Request, offers []app.Principal) ([]app.Choice, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_choice WHERE request IN (SELECT id FROM oauth_request WHERE expires < ?)`, s.now().Unix()); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_request (id, client, redirect_uri, challenge, state, status, expires) VALUES (?,?,?,?,?,?,?)`,
		r.ID, r.ClientID, r.RedirectURI, r.Challenge, r.State, r.Status, r.Expires.Unix()); err != nil {
		return nil, err
	}
	var choices []app.Choice
	deny := app.Principal{Tenant: offers[0].Tenant}
	for _, p := range append(slices.Clone(offers), deny) {
		c, digest := app.Choice{ID: random(16), Access: p.Access}, ""
		if p.Access != "" {
			digest = app.GrantDigest(p.Grant)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_choice (id, request, tenant, access, access_credential, grant_digest) VALUES (?,?,?,?,?,?)`,
			c.ID, r.ID, p.Tenant, p.Access, p.Credential, digest); err != nil {
			return nil, err
		}
		choices = append(choices, c)
	}
	return choices, tx.Commit()
}

func (s *Server) load(ctx context.Context, id string) (Request, error) {
	var r Request
	var expires int64
	err := s.DB.QueryRowContext(ctx, `SELECT id, client, redirect_uri, challenge, state, access, status, code, expires
		FROM oauth_request WHERE id = ?`, id).
		Scan(&r.ID, &r.ClientID, &r.RedirectURI, &r.Challenge, &r.State, &r.Access, &r.Status, &r.Code, &expires)
	r.Expires = time.Unix(expires, 0)
	if r.Status == "waiting" && !s.now().Before(r.Expires) {
		r.Status = "expired"
	}
	return r, err
}

// Decide records the owner's answer: the choice whose button was pressed, in a
// tenant. It answers what was decided and for which access. An access that
// changed since the owner was asked is not given: the request ends as denied.
// Errors that the owner can do something about are app.ErrChoiceGone and
// app.ErrChoiceMade.
func (s *Server) Decide(ctx context.Context, tenant, choice string) (status, access string, err error) {
	var request string
	var b binding
	err = s.DB.QueryRowContext(ctx, `SELECT request, access, access_credential, grant_digest FROM oauth_choice WHERE id = ? AND tenant = ?`, choice, tenant).
		Scan(&request, &access, &b.credential, &b.digest)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", app.ErrChoiceGone
	}
	if err != nil {
		return "", "", err
	}
	status = "denied"
	stands := access == "" || slices.ContainsFunc(s.Accesses(), func(p app.Principal) bool {
		return p.Tenant == tenant && p.Access == access && p.Credential == b.credential && app.GrantDigest(p.Grant) == b.digest
	})
	if !stands {
		access, b = "", binding{}
	} else if access != "" {
		status, b.family = "approved", random(16)
	}
	now := s.now().Unix()
	res, err := s.DB.ExecContext(ctx, `UPDATE oauth_request SET status = ?, access = ?, family = ?, access_credential = ?, grant_digest = ?
		WHERE id = ? AND status = 'waiting' AND expires > ?`, status, access, b.family, b.credential, b.digest, request, now)
	if err != nil {
		return "", "", err
	}
	if n, err := res.RowsAffected(); err != nil {
		return "", "", err
	} else if n == 1 && !stands {
		return "", "", app.ErrChoiceGone
	} else if n == 1 {
		return status, access, nil
	}
	r, err := s.load(ctx, request)
	switch {
	case err != nil:
		return "", "", err
	case r.Status == "expired":
		return "", "", app.ErrChoiceGone
	}
	return "", "", app.ErrChoiceMade
}

// status tells the waiting page where to go. The code is made here, once.
func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	req, err := s.load(r.Context(), r.URL.Query().Get("id"))
	if err != nil {
		writeJSON(w, 404, map[string]string{"status": "unknown"})
		return
	}
	redirect := func(v url.Values) string {
		u, _ := url.Parse(req.RedirectURI)
		q := u.Query()
		for k, vs := range v {
			q[k] = vs
		}
		if req.State != "" {
			q.Set("state", req.State)
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	switch req.Status {
	case "approved":
		code := random(24)
		res, err := s.DB.ExecContext(r.Context(), `UPDATE oauth_request SET status = 'coded', code = ?, expires = ? WHERE id = ? AND status = 'approved'`,
			hash(code), s.now().Add(codeLife).Unix(), req.ID)
		if n, _ := res.RowsAffected(); err != nil || n != 1 {
			writeJSON(w, 200, map[string]string{"status": "used"})
			return
		}
		writeJSON(w, 200, map[string]string{"status": "approved", "redirect": redirect(url.Values{"code": {code}})})
	case "denied", "expired":
		writeJSON(w, 200, map[string]string{"status": req.Status, "redirect": redirect(url.Values{"error": {"access_denied"}})})
	case "waiting":
		writeJSON(w, 200, map[string]string{"status": "waiting"})
	default:
		writeJSON(w, 200, map[string]string{"status": "used"})
	}
}

func (s *Server) token(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		oauthError(w, 400, "invalid_request", "the body is not a form")
		return
	}
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		s.exchange(w, r)
	case "refresh_token":
		s.refresh(w, r)
	default:
		oauthError(w, 400, "unsupported_grant_type", "authorization_code or refresh_token")
	}
}

func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	var req Request
	var expires int64
	err := s.DB.QueryRowContext(r.Context(), `SELECT id, client, redirect_uri, challenge, access, expires, family, access_credential, grant_digest
		FROM oauth_request WHERE code = ? AND status = 'coded'`, hash(f.Get("code"))).Scan(&req.ID, &req.ClientID, &req.RedirectURI,
		&req.Challenge, &req.Access, &expires, &req.bound.family, &req.bound.credential, &req.bound.digest)
	if err != nil || s.now().Unix() >= expires {
		oauthError(w, 400, "invalid_grant", "the code is unknown, used or expired")
		return
	}
	// The code works once, whatever happens next.
	if res, err := s.DB.ExecContext(r.Context(), `UPDATE oauth_request SET status = 'used' WHERE id = ? AND status = 'coded'`, req.ID); err != nil {
		oauthError(w, 500, "server_error", "")
		return
	} else if n, _ := res.RowsAffected(); n != 1 {
		oauthError(w, 400, "invalid_grant", "the code was used")
		return
	}
	sum := sha256.Sum256([]byte(f.Get("code_verifier")))
	switch {
	case f.Get("client_id") != req.ClientID:
		oauthError(w, 400, "invalid_grant", "the code was issued to another client")
	case f.Get("redirect_uri") != req.RedirectURI:
		oauthError(w, 400, "invalid_grant", "redirect_uri does not match")
	case subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(req.Challenge)) != 1:
		oauthError(w, 400, "invalid_grant", "code_verifier does not match")
	default:
		if _, err := s.holder(r.Context(), req.bound); err != nil {
			refuseHolder(w, err)
			return
		}
		s.issue(w, r.Context(), "", req.ClientID, req.Access, req.bound)
	}
}

// refuseHolder answers a client whose family stands for nobody now.
func refuseHolder(w http.ResponseWriter, err error) {
	var expired *app.ExpiredError
	if errors.Is(err, app.ErrUnknownToken) || errors.As(err, &expired) {
		oauthError(w, 400, "invalid_grant", "the access that was given has expired, was changed or is gone; ask the owner again")
		return
	}
	oauthError(w, 500, "server_error", "")
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	f := r.PostForm
	var client, access string
	var expires int64
	var b binding
	h := hash(f.Get("refresh_token"))
	err := s.DB.QueryRowContext(r.Context(), `SELECT client, access, expires, family, access_credential, grant_digest
		FROM oauth_token WHERE hash = ? AND kind = 'refresh' AND revoked = 0`, h).Scan(&client, &access, &expires, &b.family, &b.credential, &b.digest)
	if err != nil || s.now().Unix() >= expires || client != f.Get("client_id") {
		oauthError(w, 400, "invalid_grant", "the refresh token is unknown, revoked or expired")
		return
	}
	if _, err := s.holder(r.Context(), b); err != nil {
		refuseHolder(w, err)
		return
	}
	s.issue(w, r.Context(), h, client, access, b)
}

// issue gives a client the next tokens of its family. They take the place of
// the refresh token with the hash used, if any, in one step: whoever looks at
// the family in between finds it whole.
func (s *Server) issue(w http.ResponseWriter, ctx context.Context, used, client, access string, b binding) {
	at, rt := Prefix+random(32), Prefix+random(32)
	now := s.now()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		oauthError(w, 500, "server_error", "")
		return
	}
	defer func() { _ = tx.Rollback() }()
	if used != "" {
		// Refresh tokens rotate: the old one stops working.
		if res, err := tx.ExecContext(ctx, `UPDATE oauth_token SET revoked = 1 WHERE hash = ? AND revoked = 0`, used); err != nil {
			oauthError(w, 500, "server_error", "")
			return
		} else if n, _ := res.RowsAffected(); n != 1 {
			oauthError(w, 400, "invalid_grant", "the refresh token was used")
			return
		}
	}
	for _, t := range []struct {
		v, kind string
		life    time.Duration
	}{{at, "access", AccessLife}, {rt, "refresh", RefreshLife}} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_token (hash, kind, client, access, expires, revoked, family, access_credential, grant_digest)
			VALUES (?,?,?,?,?,0,?,?,?)`, hash(t.v), t.kind, client, access, now.Add(t.life).Unix(), b.family, b.credential, b.digest); err != nil {
			oauthError(w, 500, "server_error", "")
			return
		}
	}
	if err := tx.Commit(); err != nil {
		oauthError(w, 500, "server_error", "")
		return
	}
	_, _ = s.DB.ExecContext(ctx, `DELETE FROM oauth_token WHERE expires < ?`, now.Unix())
	writeJSON(w, 200, map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": int(AccessLife.Seconds()), "refresh_token": rt})
}

// Client is a registered client and what it holds.
type Client struct {
	ID       string    `json:"client_id"`
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	Accesses []string  `json:"accesses"` // of its live tokens
}

// Clients lists the registered clients.
func (s *Server) Clients(ctx context.Context) ([]Client, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT c.id, c.name, c.created, COALESCE(GROUP_CONCAT(DISTINCT t.access), '')
		FROM oauth_client c LEFT JOIN oauth_token t ON t.client = c.id AND t.revoked = 0 AND t.expires > ?
		GROUP BY c.id ORDER BY c.created`, s.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Client
	for rows.Next() {
		var c Client
		var created int64
		var accesses string
		if err := rows.Scan(&c.ID, &c.Name, &created, &accesses); err != nil {
			return nil, err
		}
		c.Created = time.Unix(created, 0).UTC()
		if accesses != "" {
			c.Accesses = strings.Split(accesses, ",")
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Revoke removes a client and every token it holds.
func (s *Server) Revoke(ctx context.Context, clientID string) (bool, error) {
	if _, err := s.DB.ExecContext(ctx, `UPDATE oauth_token SET revoked = 1 WHERE client = ?`, clientID); err != nil {
		return false, err
	}
	res, err := s.DB.ExecContext(ctx, `DELETE FROM oauth_client WHERE id = ?`, clientID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n == 1, nil
}
