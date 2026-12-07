package api

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// codes reads every Code constant declared in package apperr, so a code
// added there without a status here fails the test.
func codes(t *testing.T) []apperr.Code {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), "../apperr/apperr.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var cs []apperr.Code
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			if id, ok := v.Type.(*ast.Ident); !ok || id.Name != "Code" {
				continue
			}
			s, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			cs = append(cs, apperr.Code(s))
		}
	}
	if len(cs) < 8 {
		t.Fatalf("found only %v", cs)
	}
	return cs
}

// TestEveryCodeHasAStatus: each code maps to its own status, and a code
// nobody mapped is a 500 rather than an invalid status.
func TestEveryCodeHasAStatus(t *testing.T) {
	seen := map[int]apperr.Code{}
	for _, c := range codes(t) {
		s, ok := statusOf[c]
		if !ok || s < 400 || (s >= 500) != (c == apperr.Internal) {
			t.Errorf("%s: status %d", c, s)
		}
		if other, dup := seen[s]; dup {
			t.Errorf("%s and %s share status %d", c, other, s)
		}
		seen[s] = c
	}
	srv := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	rec := httptest.NewRecorder()
	srv.writeError(rec, apperr.New("unmapped", "x", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("an unmapped code: %d", rec.Code)
	}
}
