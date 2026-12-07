package apperr_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

func TestError(t *testing.T) {
	e := apperr.New(apperr.NotFound, "no such memory", apperr.Details{"resource": "memory"})
	wrapped := fmt.Errorf("get: %w", e)
	if e.Error() != "no such memory" || !errors.Is(wrapped, apperr.ErrNotFound) || errors.Is(wrapped, apperr.ErrInvalid) {
		t.Errorf("coded error: %v", wrapped)
	}
	if got := apperr.From(wrapped); got != e {
		t.Errorf("From a wrapped coded error: %+v", got)
	}
	if got := apperr.From(errors.New("disk on fire")); got.Code != apperr.Internal || got.Message != "internal error" ||
		got.Details != nil {
		t.Errorf("From another error: %+v", got)
	}
}
