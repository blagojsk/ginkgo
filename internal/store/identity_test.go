package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

func code(t *testing.T, what string, err error, want apperr.Code) {
	t.Helper()
	if e, ok := errors.AsType[*apperr.Error](err); !ok || e.Code != want {
		t.Errorf("%s: got %v, want %s", what, err, want)
	}
}

func TestIdentities(t *testing.T) {
	w := newWorld(t)

	// Only a linked account signs in; nobody is created by signing in.
	const iss = "https://id.example.com/realms/acme "
	_, err := w.st.ResolveIdentity(ctx, "oidc", iss+"u-1", "ana@acme.com")
	code(t, "unlinked", err, apperr.Forbidden)

	testdb.Must(t, w.st.LinkIdentity(ctx, "@Ana", "OIDC", " Ana@Acme.com "))
	_, err = w.st.ResolveIdentity(ctx, "oidc", iss+"u-1", "")
	code(t, "no verified email", err, apperr.Forbidden)
	u, err := w.st.ResolveIdentity(ctx, "oidc", iss+"u-1", "ana@acme.com")
	testdb.Must(t, err)
	if u.Handle != "ana" || u.UserID != w.ana.UserID || u.Operator {
		t.Errorf("signed in as %+v", u)
	}

	// Once bound, only the stable subject matches: a new owner of the email
	// can't sign in, the original account still can after changing it.
	_, err = w.st.ResolveIdentity(ctx, "oidc", iss+"u-2", "ana@acme.com")
	code(t, "another account with the email", err, apperr.Forbidden)
	_, err = w.st.ResolveIdentity(ctx, "oidc", "https://other.example.com u-1", "ana@acme.com")
	code(t, "the same subject at another issuer", err, apperr.Forbidden)
	for _, email := range []string{"ana@new.example.com", ""} {
		if u, err := w.st.ResolveIdentity(ctx, "oidc", iss+"u-1", email); err != nil || u.Handle != "ana" {
			t.Errorf("bound account, email now %q: %+v, %v", email, u, err)
		}
	}

	users, err := w.st.ListUsers(ctx)
	testdb.Must(t, err)
	i := slices.IndexFunc(users, func(u store.User) bool { return u.Handle == "ana" })
	if got := users[i].SignIns; !slices.Equal(got, []string{"oidc:ana@acme.com"}) {
		t.Errorf("sign-ins listed: %v", got)
	}

	// Relinking replaces the user's link; an account linked to someone else
	// is refused.
	testdb.Must(t, w.st.LinkIdentity(ctx, "ana", "oidc", "ana@other.example.com"))
	_, err = w.st.ResolveIdentity(ctx, "oidc", iss+"u-1", "ana@acme.com")
	code(t, "replaced link", err, apperr.Forbidden)
	code(t, "taken", w.st.LinkIdentity(ctx, "bob", "oidc", "ana@other.example.com"), apperr.Conflict)
	for _, provider := range []string{"google", "github", "okta"} {
		code(t, provider, w.st.LinkIdentity(ctx, "ana", provider, "ana@acme.com"), apperr.Invalid)
	}
	code(t, "account", w.st.LinkIdentity(ctx, "ana", "oidc", "ana-gh"), apperr.Invalid)
	code(t, "user", w.st.LinkIdentity(ctx, "nobody", "oidc", "x@example.com"), apperr.NotFound)

	testdb.Must(t, w.st.UnlinkIdentity(ctx, "ana", "oidc"))
	code(t, "unlink twice", w.st.UnlinkIdentity(ctx, "ana", "oidc"), apperr.NotFound)
	_, err = w.st.ResolveIdentity(ctx, "oidc", iss+"u-1", "ana@other.example.com")
	code(t, "unlinked", err, apperr.Forbidden)

	testdb.Must(t, w.st.SetOperator(ctx, "ana", true))
	testdb.Must(t, w.st.LinkIdentity(ctx, "ana", "oidc", "ana@acme.com"))
	longest := "https://id.example.com/" + strings.Repeat("i", 489) + " " + strings.Repeat("s", 255)
	if u, err := w.st.ResolveIdentity(ctx, "oidc", longest, "ana@acme.com"); err != nil || !u.Operator {
		t.Errorf("operator: %+v, %v", u, err)
	}
	code(t, "operator for nobody", w.st.SetOperator(ctx, "nobody", true), apperr.NotFound)

	for name, op := range map[string]func(ctx context.Context) error{
		"link": func(ctx context.Context) error { return w.st.LinkIdentity(ctx, "bob", "oidc", "bob@acme.com") },
		"unlink": func(ctx context.Context) error {
			testdb.Must(t, w.st.LinkIdentity(context.Background(), "dan", "oidc", "dan@acme.com"))
			return w.st.UnlinkIdentity(ctx, "dan", "oidc")
		},
		"operator": func(ctx context.Context) error { return w.st.SetOperator(ctx, "bob", false) },
		"resolve": func(ctx context.Context) error {
			_, err := w.st.ResolveIdentity(ctx, "oidc", longest, "ana@acme.com")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) { testdb.Sweep(t, op) })
	}
}
