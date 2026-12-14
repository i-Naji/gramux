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
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/i-Naji/gramux/internal/app"
	"github.com/i-Naji/gramux/internal/policy"
	"github.com/i-Naji/gramux/internal/store/sqlite"
)

// Token lifetimes.
const (
	AccessLife  = time.Hour
	RefreshLife = 30 * 24 * time.Hour
	askLife     = 5 * time.Minute // for the owner to answer, and for the page to collect it
	codeLife    = time.Minute
	unusedLife  = 24 * time.Hour // of a client that holds no token
	maxClients  = 50
	maxWaiting  = 3  // requests that wait for the owner, one of each client
	maxName     = 40 // characters of a client's name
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
	Tenant      string // whose accesses are offered
	// Check is shown on the waiting page and on the card, so that the owner
	// sees that they belong together.
	Check string
	bound binding // once approved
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
	Accesses func() []policy.Principal
	Ask      Asker
	Now      func() time.Time

	limit limiter

	doorMu sync.Mutex
	open   time.Time // until when new clients are let in
}

// Open lets new clients register and ask for consent for a time, and returns
// until when. Before the first call, and after the time, nobody can: whoever
// finds the address could otherwise fill the places for clients and requests,
// and send the owner messages. It is not kept, so a restart closes the door.
// Clients that are connected need none of this.
func (s *Server) Open(d time.Duration) (until time.Time) {
	s.doorMu.Lock()
	defer s.doorMu.Unlock()
	s.open = s.now().Add(d)
	return s.open
}

// Shut ends what Open began. A request that the owner was asked about already
// can still be answered.
func (s *Server) Shut() {
	s.doorMu.Lock()
	defer s.doorMu.Unlock()
	s.open = time.Time{}
}

// howToOpen is what a person is told who meets a closed door.
const howToOpen = "new clients are let in only while the owner allows it: on the host of the service run gramux oauth open, then try again"

func (s *Server) closed() bool {
	s.doorMu.Lock()
	defer s.doorMu.Unlock()
	return !s.now().Before(s.open)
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
func (s *Server) holder(ctx context.Context, b binding) (policy.Principal, error) {
	p, err := s.standsFor(b)
	if errors.Is(err, errGone) {
		if err := s.end(context.WithoutCancel(ctx), b.family); err != nil {
			return policy.Principal{}, fmt.Errorf("oauth: end a client's tokens: %w", err)
		}
	}
	return p, err
}

// errGone is the policy.ErrUnknownToken of a family whose access is gone or
// changed, which has to end.
var errGone = fmt.Errorf("%w: its access is gone or changed", policy.ErrUnknownToken)

// standsFor is holder without ending anything.
func (s *Server) standsFor(b binding) (policy.Principal, error) {
	if b.family == "" || b.credential == "" {
		return policy.Principal{}, policy.ErrUnknownToken // issued before families were kept
	}
	for _, p := range s.Accesses() {
		if p.Credential != b.credential || policy.GrantDigest(p.Grant) != b.digest {
			continue
		}
		if !p.Expires.IsZero() && !s.now().Before(p.Expires) {
			return policy.Principal{}, &policy.ExpiredError{At: p.Expires}
		}
		p.Credential = Credential + b.family
		return p, nil
	}
	return policy.Principal{}, errGone
}

// inTx runs do in one transaction, which commits if it returns no error. The
// database has one connection that writes: do uses tx and nothing else.
func (s *Server) inTx(ctx context.Context, do func(tx *sql.Tx) error) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := do(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func execAll(ctx context.Context, tx *sql.Tx, arg any, queries ...string) error {
	for _, q := range queries {
		if _, err := tx.ExecContext(ctx, q, arg); err != nil {
			return err
		}
	}
	return nil
}

// end revokes a family: its tokens, and the consent it starts from if that was
// not collected yet.
func (s *Server) end(ctx context.Context, family string) error {
	return s.inTx(ctx, func(tx *sql.Tx) error { return endIn(ctx, tx, family) })
}

func endIn(ctx context.Context, tx *sql.Tx, family string) error {
	return execAll(ctx, tx, family, `UPDATE oauth_token SET revoked = 1 WHERE family = ?`, `UPDATE oauth_request SET status = 'used' WHERE family = ?`)
}

// EndChanged ends, for good, every client whose access is no longer offered
// as it was when the owner agreed. Run it before serving and after the accesses
// were replaced: a client that is
// idle while the configuration is another one would come back with the old
// one. It fails when it cannot look at all of them.
func (s *Server) EndChanged(ctx context.Context) error {
	_, err := s.EndLeftBehind(ctx)
	return err
}

// EndLeftBehind is EndChanged that also says how many clients it ended.
func (s *Server) EndLeftBehind(ctx context.Context) (ended int, err error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT family, access_credential, grant_digest FROM oauth_token WHERE revoked = 0 AND expires > ? AND family <> ''
		UNION SELECT family, access_credential, grant_digest FROM oauth_request WHERE status IN ('approved', 'coded') AND family <> ''`, s.now().Unix())
	if err != nil {
		return ended, err
	}
	defer rows.Close()
	var all []binding
	for rows.Next() {
		var b binding
		if err := rows.Scan(&b.family, &b.credential, &b.digest); err != nil {
			return ended, err
		}
		all = append(all, b)
	}
	if err := rows.Err(); err != nil {
		return ended, err
	}
	for _, b := range all {
		var expired *policy.ExpiredError
		switch _, err := s.holder(ctx, b); {
		case errors.Is(err, errGone):
			ended++
		case err != nil && !errors.Is(err, policy.ErrUnknownToken) && !errors.As(err, &expired):
			return ended, err
		}
	}
	return ended, nil
}

// Authenticate says who holds a token issued here. Its errors are those of
// policy.Authority.
func (s *Server) Authenticate(ctx context.Context, token string) (policy.Principal, error) {
	var b binding
	var expires int64
	err := s.DB.QueryRowContext(ctx, `SELECT family, access_credential, grant_digest, expires FROM oauth_token
		WHERE hash = ? AND kind = 'access' AND revoked = 0 AND expires > ?`, hash(token), s.now().Unix()).Scan(&b.family, &b.credential, &b.digest, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Principal{}, policy.ErrUnknownToken
	}
	if err != nil {
		return policy.Principal{}, err
	}
	p, err := s.holder(ctx, b)
	if err != nil {
		return policy.Principal{}, err
	}
	if until := time.Unix(expires, 0); p.Expires.IsZero() || until.Before(p.Expires) {
		p.Expires = until
	}
	return p, nil
}

// Current is what a client may do now, by its credential. Once it was
// revoked, its refresh token ran out, or its access changed, that is
// policy.ErrUnknownToken. Its errors are those of policy.Authority.
func (s *Server) Current(ctx context.Context, tenant, credential string) (policy.Grant, error) {
	family, ok := strings.CutPrefix(credential, Credential)
	if !ok || family == "" {
		return policy.Grant{}, policy.ErrUnknownToken
	}
	b := binding{family: family}
	err := s.DB.QueryRowContext(ctx, `SELECT access_credential, grant_digest FROM oauth_token
		WHERE family = ? AND kind = 'refresh' AND revoked = 0 AND expires > ?`, family, s.now().Unix()).Scan(&b.credential, &b.digest)
	if errors.Is(err, sql.ErrNoRows) {
		return policy.Grant{}, policy.ErrUnknownToken
	}
	if err != nil {
		return policy.Grant{}, err
	}
	p, err := s.holder(ctx, b)
	if err != nil {
		return policy.Grant{}, err
	}
	if p.Tenant != tenant {
		return policy.Grant{}, policy.ErrUnknownToken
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
	// The owner goes by the host on the card. One with letters that look like
	// others is written in its ASCII form.
	for _, r := range u.Host {
		if r > unicode.MaxASCII {
			return false
		}
	}
	host := u.Hostname()
	return u.Scheme == "https" || u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

// plainName is a client's name as it is kept and shown: on one line, in the
// order it is written, and short.
func plainName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == unicode.ReplacementChar || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Co, unicode.Cs) {
			return -1
		}
		return r
	}, name))
	if r := []rune(name); len(r) > maxName {
		name = strings.TrimSpace(string(r[:maxName]))
	}
	if name == "" {
		return "an unnamed client"
	}
	return name
}

// tooMany answers a request over a limit.
func tooMany(w http.ResponseWriter, after time.Duration, why string) {
	w.Header().Set("Retry-After", strconv.Itoa(int(after.Seconds())))
	oauthError(w, http.StatusTooManyRequests, "temporarily_unavailable", why)
}

var errFull = errors.New("oauth: too many clients")

func (s *Server) register(w http.ResponseWriter, r *http.Request) {
	if s.closed() { // before anything is counted, stored or sent
		oauthError(w, http.StatusForbidden, "access_denied", howToOpen)
		return
	}
	if !s.limit.allow(r, s.now()) {
		tooMany(w, time.Minute, "too many requests; try again in a minute")
		return
	}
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
			oauthError(w, 400, "invalid_redirect_uri", "a redirect_uri must be https, or http to this machine, with its host in ASCII")
			return
		}
	}
	name, id := plainName(in.ClientName), "gmxc_"+random(16)
	uris, _ := json.Marshal(in.RedirectURIs)
	now := s.now()
	err := s.inTx(r.Context(), func(tx *sql.Tx) error {
		// Clients that never got anywhere make room. One that had a token stays
		// as long as its last one would have lasted, whatever ended it: it has
		// to ask again, and knows no other id than this.
		if _, err := tx.ExecContext(r.Context(), `DELETE FROM oauth_client WHERE created < ?
			AND NOT EXISTS (SELECT 1 FROM oauth_token t WHERE t.client = oauth_client.id AND t.expires > ?)
			AND NOT EXISTS (SELECT 1 FROM oauth_request q WHERE q.client = oauth_client.id AND q.status IN ('waiting', 'approved', 'coded') AND q.expires > ?)`,
			now.Add(-unusedLife).Unix(), now.Unix(), now.Unix()); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRowContext(r.Context(), `SELECT COUNT(*) FROM oauth_client`).Scan(&n); err != nil {
			return err
		}
		if n >= maxClients {
			return errFull
		}
		_, err := tx.ExecContext(r.Context(), `INSERT INTO oauth_client (id, name, redirect_uris, created) VALUES (?,?,?,?)`, id, name, string(uris), now.Unix())
		return err
	})
	switch {
	case errors.Is(err, errFull):
		oauthError(w, 400, "invalid_client_metadata", "too many clients are registered; the owner can remove some with gramux oauth revoke")
		return
	case err != nil:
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
	return plainName(name), uris, true // also one that was kept as it came
}

var waitPage = template.Must(template.New("wait").Parse(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Gramux: approve on Telegram</title>
<body style="font-family:system-ui;max-width:32rem;margin:4rem auto;padding:0 1rem;line-height:1.5">
<h1 style="font-size:1.4rem">Approve on Telegram</h1>
<p><b>{{.Client}}</b> asks to connect to your Telegram through Gramux. Your bot has sent you a message: choose which access to give it there, or deny.</p>
<p>The message has the code <b style="font-size:1.3rem;letter-spacing:.15em">{{.Check}}</b>. If it has another one, deny it.</p>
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
	if s.closed() {
		http.Error(w, "Not connected: "+howToOpen+".", http.StatusForbidden)
		return
	}
	if !s.limit.allow(r, s.now()) {
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many requests; try again in a minute", http.StatusTooManyRequests)
		return
	}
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
	if s.Ask == nil {
		back("server_error", "no owner bot is running to ask the owner")
		return
	}
	req := Request{ID: random(12), Tenant: offers[0].Tenant, ClientID: clientID, ClientName: name, RedirectURI: redirect, Check: checkCode(),
		Challenge: q.Get("code_challenge"), State: q.Get("state"), Status: "waiting", Expires: s.now().Add(askLife)}
	waiting, choices, err := s.store(r.Context(), req, offers)
	switch {
	case errors.Is(err, errBusy):
		// Not sent back to the client: it would ask again at once.
		w.Header().Set("Retry-After", strconv.Itoa(int(askLife.Seconds())))
		http.Error(w, "another request waits for the owner's answer on Telegram; answer it, or try again in five minutes", http.StatusTooManyRequests)
		return
	case err != nil:
		back("server_error", "the request could not be stored")
		return
	}
	if choices != nil { // otherwise the owner was asked about it already
		if err := s.Ask(r.Context(), waiting, choices); err != nil {
			s.drop(context.WithoutCancel(r.Context()), waiting.ID)
			back("server_error", "the owner could not be asked on Telegram")
			return
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; connect-src 'self'; style-src 'unsafe-inline'")
	_ = waitPage.Execute(w, map[string]string{"Client": name, "ID": waiting.ID, "Check": waiting.Check})
}

// checkCode is a short code for a person to compare.
func checkCode() string {
	const letters = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // none that look alike
	code := make([]byte, 4)
	for i := range code {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		if err != nil {
			panic(err)
		}
		code[i] = letters[n.Int64()]
	}
	return string(code)
}

// errBusy means that enough requests wait for the owner already.
var errBusy = errors.New("oauth: another request waits")

// drop forgets a request that the owner was never asked about.
func (s *Server) drop(ctx context.Context, id string) {
	_ = s.inTx(ctx, func(tx *sql.Tx) error {
		return execAll(ctx, tx, id, `DELETE FROM oauth_choice WHERE request = ?`, `DELETE FROM oauth_request WHERE id = ?`)
	})
}

// store keeps a request with a choice for each access that is offered, and one
// to deny. A choice is a button. Its id is random, so it stands for nothing but
// what is stored here: the access as it is now, which is what the owner sees.
// If the very same request is there already, waiting or approved and not yet
// collected, it returns that one, without choices.
func (s *Server) store(ctx context.Context, r Request, offers []policy.Principal) (waiting Request, choices []app.Choice, err error) {
	waiting = r
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		now := s.now()
		for _, q := range []struct {
			sql string
			at  time.Time
		}{{`DELETE FROM oauth_choice WHERE request IN (SELECT id FROM oauth_request WHERE expires < ?)`, now},
			{`DELETE FROM oauth_request WHERE expires < ?`, now.Add(-unusedLife)}} {
			if _, err := tx.ExecContext(ctx, q.sql, q.at.Unix()); err != nil {
				return err
			}
		}
		err := tx.QueryRowContext(ctx, `SELECT id, shown_code FROM oauth_request WHERE client = ? AND challenge = ? AND redirect_uri = ? AND state = ?
			AND status IN ('waiting', 'approved') AND expires > ?`, r.ClientID, r.Challenge, r.RedirectURI, r.State, now.Unix()).Scan(&waiting.ID, &waiting.Check)
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		waiting = r
		var mine, all int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE client = ?), count(*) FROM oauth_request WHERE status = 'waiting' AND expires > ?`,
			r.ClientID, now.Unix()).Scan(&mine, &all); err != nil {
			return err
		}
		if mine > 0 || all >= maxWaiting {
			return errBusy
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_request (id, client, redirect_uri, challenge, state, status, expires, shown_code) VALUES (?,?,?,?,?,?,?,?)`,
			r.ID, r.ClientID, r.RedirectURI, r.Challenge, r.State, r.Status, r.Expires.Unix(), r.Check); err != nil {
			return err
		}
		deny := policy.Principal{Tenant: offers[0].Tenant}
		for _, p := range append(slices.Clone(offers), deny) {
			c, digest := app.Choice{ID: random(16), Access: p.Access}, ""
			if p.Access != "" {
				digest = policy.GrantDigest(p.Grant)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_choice (id, request, tenant, access, access_credential, grant_digest) VALUES (?,?,?,?,?,?)`,
				c.ID, r.ID, p.Tenant, p.Access, p.Credential, digest); err != nil {
				return err
			}
			choices = append(choices, c)
		}
		return nil
	})
	return waiting, choices, err
}

func (s *Server) load(ctx context.Context, id string) (Request, error) {
	var r Request
	var expires int64
	err := s.DB.QueryRowContext(ctx, `SELECT id, client, redirect_uri, challenge, state, access, status, code, expires
		FROM oauth_request WHERE id = ?`, id).
		Scan(&r.ID, &r.ClientID, &r.RedirectURI, &r.Challenge, &r.State, &r.Access, &r.Status, &r.Code, &expires)
	r.Expires = time.Unix(expires, 0)
	if (r.Status == "waiting" || r.Status == "approved") && s.now().Unix() >= expires {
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
	stands := access == "" || slices.ContainsFunc(s.Accesses(), func(p policy.Principal) bool {
		return p.Tenant == tenant && p.Access == access && p.Credential == b.credential && policy.GrantDigest(p.Grant) == b.digest
	})
	if !stands {
		access, b = "", binding{}
	} else if access != "" {
		status, b.family = "approved", random(16)
	}
	// The page that waits collects it within another five minutes, or never.
	now := s.now()
	res, err := s.DB.ExecContext(ctx, `UPDATE oauth_request SET status = ?, access = ?, family = ?, access_credential = ?, grant_digest = ?, expires = ?
		WHERE id = ? AND status = 'waiting' AND expires > ?`, status, access, b.family, b.credential, b.digest, now.Add(askLife).Unix(), request, now.Unix())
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
	if errors.Is(err, sql.ErrNoRows) {
		writeJSON(w, 404, map[string]string{"status": "unknown"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"status": "waiting"}) // the page looks again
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
		res, err := s.DB.ExecContext(r.Context(), `UPDATE oauth_request SET status = 'coded', code = ?, expires = ? WHERE id = ? AND status = 'approved' AND expires > ?`,
			hash(code), s.now().Add(codeLife).Unix(), req.ID, s.now().Unix())
		if err != nil {
			writeJSON(w, 500, map[string]string{"status": "waiting"}) // the page looks again
			return
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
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

// refused is the answer to a token request that is wrong. What the transaction
// did before it stands.
type refused string

func (r refused) Error() string { return string(r) }

// grant answers a token request with what do issues in one transaction: all of
// it or nothing. A refusal that do returns as refused commits what it did.
func (s *Server) grant(w http.ResponseWriter, ctx context.Context, do func(tx *sql.Tx) (map[string]any, error)) {
	var out map[string]any
	var no refused
	err := s.inTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = do(tx)
		if errors.As(err, &no) {
			return nil
		}
		return err
	})
	switch {
	case err != nil:
		oauthError(w, 500, "server_error", "")
	case no != "":
		oauthError(w, 400, "invalid_grant", string(no))
	default:
		writeJSON(w, 200, out)
		_, _ = s.DB.ExecContext(context.WithoutCancel(ctx), `DELETE FROM oauth_token WHERE expires < ?`, s.now().Unix())
	}
}

// stillStands refuses a family whose access is not the one that was given, and
// ends it in the same transaction.
func (s *Server) stillStands(ctx context.Context, tx *sql.Tx, b binding) error {
	_, err := s.standsFor(b)
	if errors.Is(err, errGone) {
		if err := endIn(ctx, tx, b.family); err != nil {
			return err
		}
	}
	var expired *policy.ExpiredError
	if errors.Is(err, policy.ErrUnknownToken) || errors.As(err, &expired) {
		return refused("the access that was given has expired, was changed or is gone; ask the owner again")
	}
	return err
}

// registered refuses a client that was revoked or dropped.
func registered(ctx context.Context, tx *sql.Tx, client string) error {
	var there bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM oauth_client WHERE id = ?)`, client).Scan(&there); err != nil {
		return err
	}
	if !there {
		return refused("the client is not registered any more")
	}
	return nil
}

func (s *Server) exchange(w http.ResponseWriter, r *http.Request) {
	f, ctx := r.PostForm, r.Context()
	s.grant(w, ctx, func(tx *sql.Tx) (map[string]any, error) {
		var req Request
		var expires int64
		err := tx.QueryRowContext(ctx, `SELECT id, client, redirect_uri, challenge, access, expires, family, access_credential, grant_digest
			FROM oauth_request WHERE code = ? AND status = 'coded'`, hash(f.Get("code"))).Scan(&req.ID, &req.ClientID, &req.RedirectURI,
			&req.Challenge, &req.Access, &expires, &req.bound.family, &req.bound.credential, &req.bound.digest)
		if errors.Is(err, sql.ErrNoRows) || err == nil && s.now().Unix() >= expires {
			return nil, refused("the code is unknown, used or expired")
		}
		if err != nil {
			return nil, err
		}
		// Who cannot prove that the code is theirs does not use it up.
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		switch {
		case f.Get("client_id") != req.ClientID:
			return nil, refused("the code was issued to another client")
		case f.Get("redirect_uri") != req.RedirectURI:
			return nil, refused("redirect_uri does not match")
		case subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(req.Challenge)) != 1:
			return nil, refused("code_verifier does not match")
		}
		if err := registered(ctx, tx, req.ClientID); err != nil {
			return nil, err
		}
		if err := s.stillStands(ctx, tx, req.bound); err != nil {
			return nil, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_request SET status = 'used' WHERE id = ?`, req.ID); err != nil {
			return nil, err
		}
		return s.issue(ctx, tx, req.ClientID, req.Access, req.bound)
	})
}

func (s *Server) refresh(w http.ResponseWriter, r *http.Request) {
	f, ctx := r.PostForm, r.Context()
	s.grant(w, ctx, func(tx *sql.Tx) (map[string]any, error) {
		var client, access string
		var expires int64
		var used bool
		var b binding
		h := hash(f.Get("refresh_token"))
		err := tx.QueryRowContext(ctx, `SELECT client, access, expires, revoked, family, access_credential, grant_digest
			FROM oauth_token WHERE hash = ? AND kind = 'refresh'`, h).Scan(&client, &access, &expires, &used, &b.family, &b.credential, &b.digest)
		const unknown = refused("the refresh token is unknown, revoked or expired")
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil, unknown
		case err != nil:
			return nil, err
		case used:
			// Two have it: the client, and someone who took it. Nobody can
			// tell which of them came first, so neither goes on.
			if b.family != "" {
				if err := endIn(ctx, tx, b.family); err != nil {
					return nil, err
				}
			}
			return nil, unknown
		case s.now().Unix() >= expires, client != f.Get("client_id"):
			return nil, unknown
		}
		if err := registered(ctx, tx, client); err != nil {
			return nil, err
		}
		if err := s.stillStands(ctx, tx, b); err != nil {
			return nil, err
		}
		// Refresh tokens rotate: the old one stops working.
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_token SET revoked = 1 WHERE hash = ?`, h); err != nil {
			return nil, err
		}
		return s.issue(ctx, tx, client, access, b)
	})
}

// issue gives a client the next tokens of its family.
func (s *Server) issue(ctx context.Context, tx *sql.Tx, client, access string, b binding) (map[string]any, error) {
	at, rt := Prefix+random(32), Prefix+random(32)
	now := s.now()
	for _, t := range []struct {
		v, kind string
		life    time.Duration
	}{{at, "access", AccessLife}, {rt, "refresh", RefreshLife}} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO oauth_token (hash, kind, client, access, expires, revoked, family, access_credential, grant_digest)
			VALUES (?,?,?,?,?,0,?,?,?)`, hash(t.v), t.kind, client, access, now.Add(t.life).Unix(), b.family, b.credential, b.digest); err != nil {
			return nil, err
		}
	}
	return map[string]any{"access_token": at, "token_type": "Bearer", "expires_in": int(AccessLife.Seconds()), "refresh_token": rt}, nil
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

// Revoke removes a client with all it has: its tokens, codes, and requests that
// wait or were approved.
func (s *Server) Revoke(ctx context.Context, clientID string) (found bool, err error) {
	err = s.inTx(ctx, func(tx *sql.Tx) error {
		if err := execAll(ctx, tx, clientID, `UPDATE oauth_token SET revoked = 1 WHERE client = ?`,
			`DELETE FROM oauth_choice WHERE request IN (SELECT id FROM oauth_request WHERE client = ?)`,
			`UPDATE oauth_request SET status = 'used' WHERE client = ?`); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `DELETE FROM oauth_client WHERE id = ?`, clientID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		found = n == 1
		return err
	})
	return found && err == nil, err
}
