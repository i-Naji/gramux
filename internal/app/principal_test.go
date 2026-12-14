package app_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/i-Naji/gramux/internal/caps"
	"github.com/i-Naji/gramux/internal/policy"
)

// The digest of a grant has to change with everything that decides what the
// grant allows. A field added to Grant is seen here by itself.
func TestAGrantDigestCoversEveryFieldButTheExpiry(t *testing.T) {
	var base policy.Grant
	before := policy.GrantDigest(base)
	var change func(name string, v reflect.Value)
	change = func(name string, v reflect.Value) {
		switch v.Kind() {
		case reflect.String:
			v.SetString("x")
		case reflect.Int, reflect.Int64:
			v.SetInt(7)
		case reflect.Float64:
			v.SetFloat(7)
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			change(name, v.Index(0))
		default:
			t.Fatalf("%s is a %s: teach this test to change one, and see that GrantDigest covers it", name, v.Kind())
		}
	}
	var walk func(prefix string, typ reflect.Type, at func(g *policy.Grant) reflect.Value)
	walk = func(prefix string, typ reflect.Type, at func(g *policy.Grant) reflect.Value) {
		for i := range typ.NumField() {
			f := typ.Field(i)
			name := prefix + f.Name
			field := func(g *policy.Grant) reflect.Value { return at(g).Field(i) }
			g := base
			switch {
			case f.Type == reflect.TypeFor[time.Time]():
				field(&g).Set(reflect.ValueOf(time.Unix(1, 0)))
			case f.Type.Kind() == reflect.Struct:
				walk(name+".", f.Type, field)
				continue
			default:
				change(name, field(&g))
			}
			if changed := policy.GrantDigest(g) != before; changed != (name != "Expires") {
				t.Errorf("%s: digest changed = %v", name, changed)
			}
		}
	}
	walk("", reflect.TypeFor[policy.Grant](), func(g *policy.Grant) reflect.Value { return reflect.ValueOf(g).Elem() })
}

func TestAGrantDigestDoesNotDependOnTheOrderOfLists(t *testing.T) {
	a := policy.Grant{Name: "a", Tenant: "T", Accounts: []string{"x", "y"}, Scopes: []string{"read", "send"}, SendTo: []string{"user:1", "user:2"}}
	b := policy.Grant{Name: "a", Tenant: "T", Accounts: []string{"y", "x"}, Scopes: []string{"send", "read", "read"}, SendTo: []string{"user:2", "user:1"}, Bots: []string{}}
	if policy.GrantDigest(a) != policy.GrantDigest(b) {
		t.Error("the same permissions in another order have another digest")
	}
	if !slices.Equal(b.Accounts, []string{"y", "x"}) {
		t.Errorf("the grant itself was sorted: %v", b.Accounts)
	}
	// Kept in databases: it has to be the same after a restart and an update.
	if got, want := policy.GrantDigest(a), "b3e7599134968880ea67fc1764d68be4c45ea73689a32cf74cc9a8e28cb043d2"; got != want {
		t.Errorf("digest %s, want %s: a new form ends every client's connection and every waiting approval", got, want)
	}
	capped := a
	capped.Caps = caps.Limits{PerDay: 5, Deletes: 2}
	if got, want := policy.GrantDigest(capped), "856d93038833462f95eab8e8157d332883a33e991edb567f5ce636fd2c7b6bd2"; got != want {
		t.Errorf("digest with caps %s, want %s: a new field of caps.Limits needs omitempty", got, want)
	}
	moved := a
	moved.SendTo, moved.ReadChats = nil, a.SendTo
	if policy.GrantDigest(a) == policy.GrantDigest(moved) {
		t.Error("the same chats on another list have the same digest")
	}
}

func TestARequestCarriesItsPrincipal(t *testing.T) {
	if p, ok := policy.PrincipalFrom(context.Background()); ok || p.Credential != "" {
		t.Errorf("a request of nobody: %+v", p)
	}
	in := policy.Principal{Tenant: "T1", Access: "owner", Credential: "t:1", Grant: owner}
	if p, ok := policy.PrincipalFrom(policy.WithPrincipal(ctx, in)); !ok || p.Credential != "t:1" || p.Grant.Name != "owner" {
		t.Errorf("principal %+v %v", p, ok)
	}
}
