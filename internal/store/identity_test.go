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
	_, err := w.st.ResolveIdentity(ctx, "google", "g-1", "ana@acme.com")
	code(t, "unlinked", err, apperr.Forbidden)

	testdb.Must(t, w.st.LinkIdentity(ctx, "@Ana", "Google", " Ana@Acme.com "))
	testdb.Must(t, w.st.LinkIdentity(ctx, "ana", "github", "@Ana-GH"))
	u, err := w.st.ResolveIdentity(ctx, "google", "g-1", "ana@acme.com")
	testdb.Must(t, err)
	if u.Handle != "ana" || u.UserID != w.ana.UserID || u.Operator {
		t.Errorf("signed in as %+v", u)
	}

	// Once bound, only the stable subject matches: a new owner of the email
	// can't sign in, the original account still can after changing it.
	_, err = w.st.ResolveIdentity(ctx, "google", "g-2", "ana@acme.com")
	code(t, "another account with the email", err, apperr.Forbidden)
	if u, err := w.st.ResolveIdentity(ctx, "google", "g-1", "ana@new.example.com"); err != nil || u.Handle != "ana" {
		t.Errorf("bound account after an email change: %+v, %v", u, err)
	}
	_, err = w.st.ResolveIdentity(ctx, "github", "7", "")
	code(t, "no verified hint", err, apperr.Forbidden)
	if u, err := w.st.ResolveIdentity(ctx, "github", "7", "ana-gh"); err != nil || u.Handle != "ana" {
		t.Errorf("github: %+v, %v", u, err)
	}

	const sub = "https://id.example.com/realms/acme u-1" // an oidc subject comes after its issuer
	testdb.Must(t, w.st.LinkIdentity(ctx, "bob", "OIDC", "Bob@Acme.com"))
	_, err = w.st.ResolveIdentity(ctx, "google", "u-1", "bob@acme.com")
	code(t, "linked at another provider", err, apperr.Forbidden)
	if u, err := w.st.ResolveIdentity(ctx, "oidc", sub, "bob@acme.com"); err != nil || u.Handle != "bob" {
		t.Errorf("oidc: %+v, %v", u, err)
	}
	if u, err := w.st.ResolveIdentity(ctx, "oidc", sub, ""); err != nil || u.Handle != "bob" {
		t.Errorf("oidc, bound, no email: %+v, %v", u, err)
	}
	_, err = w.st.ResolveIdentity(ctx, "oidc", "https://other.example.com u-1", "bob@acme.com")
	code(t, "the same subject at another issuer", err, apperr.Forbidden)
	long := "https://id.example.com/" + strings.Repeat("i", 480) + " " + strings.Repeat("s", 255)
	testdb.Must(t, w.st.LinkIdentity(ctx, "bob", "oidc", "bob@acme.com"))
	if u, err := w.st.ResolveIdentity(ctx, "oidc", long, "bob@acme.com"); err != nil || u.Handle != "bob" {
		t.Errorf("oidc, the longest subject: %+v, %v", u, err)
	}

	users, err := w.st.ListUsers(ctx)
	testdb.Must(t, err)
	i := slices.IndexFunc(users, func(u store.User) bool { return u.Handle == "ana" })
	if got := users[i].SignIns; !slices.Equal(got, []string{"github:ana-gh", "google:ana@acme.com"}) {
		t.Errorf("sign-ins listed: %v", got)
	}

	// Relinking replaces the user's link for that provider; an account
	// linked to someone else is refused.
	testdb.Must(t, w.st.LinkIdentity(ctx, "ana", "google", "ana@other.example.com"))
	_, err = w.st.ResolveIdentity(ctx, "google", "g-1", "ana@acme.com")
	code(t, "replaced link", err, apperr.Forbidden)
	code(t, "taken", w.st.LinkIdentity(ctx, "bob", "google", "ana@other.example.com"), apperr.Conflict)
	code(t, "provider", w.st.LinkIdentity(ctx, "ana", "okta", "x"), apperr.Invalid)
	code(t, "account", w.st.LinkIdentity(ctx, "ana", "google", " "), apperr.Invalid)
	code(t, "user", w.st.LinkIdentity(ctx, "nobody", "google", "x@example.com"), apperr.NotFound)

	testdb.Must(t, w.st.UnlinkIdentity(ctx, "ana", "github"))
	code(t, "unlink twice", w.st.UnlinkIdentity(ctx, "ana", "github"), apperr.NotFound)
	_, err = w.st.ResolveIdentity(ctx, "github", "7", "ana-gh")
	code(t, "unlinked", err, apperr.Forbidden)

	testdb.Must(t, w.st.SetOperator(ctx, "ana", true))
	testdb.Must(t, w.st.LinkIdentity(ctx, "ana", "github", "ana-gh"))
	if u, err := w.st.ResolveIdentity(ctx, "github", "7", "ana-gh"); err != nil || !u.Operator {
		t.Errorf("operator: %+v, %v", u, err)
	}
	code(t, "operator for nobody", w.st.SetOperator(ctx, "nobody", true), apperr.NotFound)

	for name, op := range map[string]func(ctx context.Context) error{
		"link": func(ctx context.Context) error { return w.st.LinkIdentity(ctx, "bob", "github", "bob-gh") },
		"unlink": func(ctx context.Context) error {
			testdb.Must(t, w.st.LinkIdentity(context.Background(), "dan", "github", "dan-gh"))
			return w.st.UnlinkIdentity(ctx, "dan", "github")
		},
		"operator": func(ctx context.Context) error { return w.st.SetOperator(ctx, "bob", false) },
		"resolve": func(ctx context.Context) error {
			_, err := w.st.ResolveIdentity(ctx, "github", "7", "ana-gh")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) { testdb.Sweep(t, op) })
	}
}
