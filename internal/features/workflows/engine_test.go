package workflows

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// FTR.HMR.CMN-0007 qa CT-28: a panic of an effect handler becomes an error of
// the effect instead of crashing the worker.
func TestCT28CallEffectRecoversPanic(t *testing.T) {
	h := EffectHandler{Do: func(context.Context, RunRef, json.RawMessage) ([]NewEvent, error) {
		panic("boom")
	}}
	out, err := callEffect(context.Background(), h, RunRef{ID: uuid.New()}, nil)
	if len(out) != 0 || err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("out=%v err=%v", out, err)
	}
}
