package controlplane_test

import (
	"github.com/kkang3290/route-mind/internal/controlplane"
	"github.com/kkang3290/route-mind/pkg/llm"
	"math"
	"reflect"
	"testing"
)

func TestPriceArithmeticRoundsOnceAndRejectsOverflow(t *testing.T) {
	p := &llm.Price{Version: "v1", InputMicros: 1500000, OutputMicros: 2000000}
	cost, e := controlplane.Cost(p, llm.Usage{Known: true, InputTokens: 3, OutputTokens: 2})
	if e != nil || cost == nil || *cost != 9 {
		t.Fatalf("cost=%v err=%v want 9 micros", cost, e)
	}
	if v, e := controlplane.Cost(nil, llm.Usage{Known: true}); e != nil || v != nil {
		t.Fatal("missing price became free")
	}
	if _, e := controlplane.Cost(&llm.Price{Version: "bad", InputMicros: math.MaxInt64}, llm.Usage{Known: true, InputTokens: math.MaxInt64}); e == nil {
		t.Fatal("overflow accepted")
	}
}
func TestPermissionIntersectionNeverWidensChild(t *testing.T) {
	got := controlplane.Intersect([]string{"small", "strong"}, nil, []string{"small", "denied"})
	if !reflect.DeepEqual(got, []string{"small"}) {
		t.Fatalf("permissions widened: %v", got)
	}
	got = controlplane.Intersect([]string{"small"}, []string{"strong"})
	if got == nil || len(got) != 0 {
		t.Fatalf("empty intersection became unrestricted: %v", got)
	}
	if got := controlplane.Intersect(nil, nil); got != nil {
		t.Fatalf("all inherited permissions must remain nil: %v", got)
	}
	for _, lists := range [][][]string{{{}, nil, {"small"}}, {nil, {"small"}, {}}} {
		if got := controlplane.Intersect(lists...); got == nil || len(got) != 0 {
			t.Fatalf("explicit deny-all must stay non-nil and empty: %v", got)
		}
	}
}
func TestPolicyRejectsNegativeAndUnboundedModelState(t *testing.T) {
	if e := (controlplane.Policy{Limits: controlplane.Limits{TPM: -1}}).Validate(); e == nil {
		t.Fatal("negative quota accepted")
	}
}
