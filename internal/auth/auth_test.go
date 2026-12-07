package auth_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/blagojsk/ginkgo/internal/apperr"
	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/store"
	"github.com/blagojsk/ginkgo/internal/testdb"
)

func setup(t *testing.T) *auth.Auth {
	t.Helper()
	pool := testdb.Pool(t)
	st := store.New(pool)
	_, err := st.CreateOrg(context.Background(), "acme", "")
	testdb.Must(t, err)
	_, err = st.CreateUser(context.Background(), "ana", "")
	testdb.Must(t, err)
	_, err = st.CreateWorkspace(context.Background(), "acme/payments", "")
	testdb.Must(t, err)
	return auth.New(pool)
}

func refused(t *testing.T, what string, err error, code apperr.Code, details apperr.Details) {
	t.Helper()
	e, ok := errors.AsType[*apperr.Error](err)
	if !ok || e.Code != code || !reflect.DeepEqual(e.Details, details) {
		t.Errorf("%s: got %#v, want %s %v", what, err, code, details)
	}
}

func TestKeys(t *testing.T) {
	a, ctx := setup(t), context.Background()
	user, userSecret, err := a.CreateUserKey(ctx, " @Ana ", "laptop")
	testdb.Must(t, err)
	_, _, err = a.CreateOrgKey(ctx, "acme", "ci")
	testdb.Must(t, err)
	_, pinnedSecret, err := a.CreateOrgKey(ctx, "ACME/payments", "deploy")
	testdb.Must(t, err)
	if user.Owner != "@ana" || user.Kind != "user" || !strings.HasPrefix(userSecret, "gk_") {
		t.Errorf("user key: %+v", user)
	}
	p, err := a.Verify(ctx, pinnedSecret)
	testdb.Must(t, err)
	if p.OrgSlug != "acme" || p.Workspace != "acme/payments" || p.UserID != "" || p.KeyName != "deploy" {
		t.Errorf("pinned key: %+v", p)
	}

	_, _, err = a.CreateUserKey(ctx, "ana", " ")
	refused(t, "no name", err, apperr.Invalid, apperr.Details{"field": "name", "reason": "malformed"})
	_, _, err = a.CreateUserKey(ctx, "ana", strings.Repeat("n", 129))
	refused(t, "long name", err, apperr.Invalid, apperr.Details{"field": "name", "reason": "malformed"})
	_, _, err = a.CreateUserKey(ctx, "nobody", "x")
	refused(t, "no user", err, apperr.Invalid, apperr.Details{"field": "owner", "reason": "not_found"})
	_, _, err = a.CreateOrgKey(ctx, "acme/nope", "x")
	refused(t, "no workspace", err, apperr.Invalid, apperr.Details{"field": "owner", "reason": "not_found"})

	testdb.Must(t, a.RevokeKey(ctx, user.ID))
	refused(t, "revoke twice", a.RevokeKey(ctx, user.ID), apperr.Invalid,
		apperr.Details{"field": "id", "reason": "not_found"})
	for _, key := range []string{userSecret, "gk_short", "nope"} {
		if _, err := a.Verify(ctx, key); !errors.Is(err, apperr.ErrUnauthorized) {
			t.Errorf("verify %q: %v", key, err)
		}
	}

	ks, err := a.ListKeys(ctx)
	testdb.Must(t, err)
	var got []string
	for _, k := range ks {
		got = append(got, k.Owner+" "+k.Kind+" "+k.Name+" "+map[bool]string{true: "revoked", false: "active"}[k.RevokedAt != nil])
	}
	want := []string{"acme org ci active", "acme/payments workspace deploy active", "@ana user laptop revoked"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("keys: %v", got)
	}
}

func TestDatabaseFailures(t *testing.T) {
	a := setup(t)
	_, secret, err := a.CreateUserKey(context.Background(), "ana", "laptop")
	testdb.Must(t, err)
	for name, op := range map[string]func(ctx context.Context) error{
		"verify": func(ctx context.Context) error {
			a.InvalidateAll()
			_, err := a.Verify(ctx, secret)
			return err
		},
		"create user key": func(ctx context.Context) error { _, _, err := a.CreateUserKey(ctx, "ana", "x"); return err },
		"create org key":  func(ctx context.Context) error { _, _, err := a.CreateOrgKey(ctx, "acme", "x"); return err },
		"revoke": func(ctx context.Context) error {
			k, _, err := a.CreateUserKey(context.Background(), "ana", "x")
			testdb.Must(t, err)
			return a.RevokeKey(ctx, k.ID)
		},
		"list": func(ctx context.Context) error { _, err := a.ListKeys(ctx); return err },
	} {
		t.Run(name, func(t *testing.T) { testdb.Sweep(t, op) })
	}
}
