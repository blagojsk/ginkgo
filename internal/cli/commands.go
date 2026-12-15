package cli

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/blagojsk/ginkgo/internal/auth"
	"github.com/blagojsk/ginkgo/internal/db"
	"github.com/blagojsk/ginkgo/internal/store"
)

type deps struct {
	env
	pool *pgxpool.Pool
	st   *store.Store
	au   *auth.Auth
}

type command func(ctx context.Context, d deps, args []string) error

// commands maps the first one or two words to the command and the number of
// words it needs at least.
var commands = map[string]struct {
	minArgs int
	run     command
}{
	"serve":                   {1, serve},
	"migrate":                 {1, migrate},
	"org create":              {3, orgCreate},
	"org add-member":          {4, orgAddMember},
	"org remove-member":       {4, orgRemoveMember},
	"user create":             {3, userCreate},
	"user link":               {5, userLink},
	"user unlink":             {4, userUnlink},
	"user operator":           {4, userOperator},
	"workspace create":        {3, workspaceCreate},
	"workspace add-member":    {4, workspaceAddMember},
	"workspace remove-member": {4, workspaceRemoveMember},
	"key create":              {4, keyCreate},
	"key revoke":              {3, keyRevoke},
	"key list":                {2, keyList},
}

func lookup(args []string) (command, error) {
	c, ok := commands[args[0]]
	if !ok && len(args) > 1 {
		c, ok = commands[args[0]+" "+args[1]]
	}
	if !ok || len(args) < c.minArgs {
		return nil, errUsage
	}
	return c.run, nil
}

// rest joins the optional trailing words, e.g. a display name.
func rest(args []string, from int) string { return strings.Join(args[min(from, len(args)):], " ") }

// arg is the optional word at i, or "".
func arg(args []string, i int) string {
	if i < len(args) {
		return args[i]
	}
	return ""
}

func handle(s string) string { return strings.TrimPrefix(s, "@") }

func migrate(ctx context.Context, d deps, _ []string) error {
	return db.MigrateFS(ctx, d.pool, db.Migrations(), slog.New(slog.NewTextHandler(d.stderr, nil)))
}

func orgCreate(ctx context.Context, d deps, args []string) error {
	o, err := d.st.CreateOrg(ctx, args[2], rest(args, 3))
	if err != nil {
		return err
	}
	fmt.Fprintln(d.stdout, "created org", o.Slug)
	return nil
}

func orgAddMember(ctx context.Context, d deps, args []string) error {
	return d.st.SetOrgMember(ctx, args[2], handle(args[3]), arg(args, 4))
}

func orgRemoveMember(ctx context.Context, d deps, args []string) error {
	return d.st.RemoveOrgMember(ctx, args[2], handle(args[3]))
}

func userCreate(ctx context.Context, d deps, args []string) error {
	u, err := d.st.CreateUser(ctx, handle(args[2]), rest(args, 3))
	if err != nil {
		return err
	}
	fmt.Fprintln(d.stdout, "created user @"+u.Handle)
	return nil
}

func userLink(ctx context.Context, d deps, args []string) error {
	if err := d.st.LinkIdentity(ctx, handle(args[2]), args[3], args[4]); err != nil {
		return err
	}
	fmt.Fprintf(d.stdout, "@%s may sign in with %s account %s\n", handle(args[2]), args[3], args[4])
	return nil
}

func userUnlink(ctx context.Context, d deps, args []string) error {
	return d.st.UnlinkIdentity(ctx, handle(args[2]), args[3])
}

func userOperator(ctx context.Context, d deps, args []string) error {
	switch args[3] {
	case "on", "off":
		return d.st.SetOperator(ctx, handle(args[2]), args[3] == "on")
	}
	return errUsage
}

func workspaceCreate(ctx context.Context, d deps, args []string) error {
	w, err := d.st.CreateWorkspace(ctx, args[2], rest(args, 3))
	if err != nil {
		return err
	}
	fmt.Fprintln(d.stdout, "created workspace", w.Path)
	return nil
}

func workspaceAddMember(ctx context.Context, d deps, args []string) error {
	return d.st.SetWorkspaceMember(ctx, args[2], handle(args[3]), arg(args, 4))
}

func workspaceRemoveMember(ctx context.Context, d deps, args []string) error {
	return d.st.RemoveWorkspaceMember(ctx, args[2], handle(args[3]))
}

func keyCreate(ctx context.Context, d deps, args []string) error {
	var (
		k      *auth.Key
		secret string
		err    error
	)
	if h, isUser := strings.CutPrefix(args[2], "@"); isUser {
		k, secret, err = d.au.CreateUserKey(ctx, h, rest(args, 3))
	} else {
		k, secret, err = d.au.CreateOrgKey(ctx, args[2], rest(args, 3))
	}
	if err != nil {
		return err
	}
	fmt.Fprintf(d.stderr, "created %s key %q for %s (id %s)\nAPI key (shown once):\n", k.Kind, k.Name, k.Owner, k.ID)
	fmt.Fprintln(d.stdout, secret)
	return nil
}

func keyRevoke(ctx context.Context, d deps, args []string) error { return d.au.RevokeKey(ctx, args[2]) }

func keyList(ctx context.Context, d deps, _ []string) error {
	ks, err := d.au.ListKeys(ctx)
	if err != nil {
		return err
	}
	tw := tabwriter.NewWriter(d.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tOWNER\tKIND\tNAME\tCREATED\tSTATUS")
	for _, k := range ks {
		status := "active"
		if k.RevokedAt != nil {
			status = "revoked " + k.RevokedAt.Format(time.DateOnly)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", k.ID, k.Owner, k.Kind, k.Name, k.CreatedAt.Format(time.DateOnly),
			status)
	}
	return tw.Flush()
}
