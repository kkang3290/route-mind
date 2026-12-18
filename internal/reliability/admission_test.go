package reliability

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/kkang3290/route-mind/pkg/llm"
)

func TestLocalAdmissionEvictsIdleBuckets(t *testing.T) {
	adm, err := NewLocalAdmission(32, 4, 60000, 1)
	if err != nil {
		t.Fatal(err)
	}
	la := adm.(*localAdmission)
	for i := range 1100 {
		id := "p-" + strconv.Itoa(i)
		p, err := adm.Acquire(context.Background(), id)
		if err != nil {
			t.Fatalf("acquire %s: %v", id, err)
		}
		_ = p.Complete(llm.AttemptOutcome{Kind: llm.OutcomeNeutral})
	}
	// Advance idle timestamps so buckets refill past burst and become evictable.
	la.mu.Lock()
	past := time.Now().Add(-time.Minute)
	for _, b := range la.buckets {
		b.at = past
	}
	la.mu.Unlock()

	p, err := adm.Acquire(context.Background(), "fresh")
	if err != nil {
		t.Fatal(err)
	}
	_ = p.Complete(llm.AttemptOutcome{Kind: llm.OutcomeNeutral})

	la.mu.Lock()
	remaining := len(la.buckets)
	la.mu.Unlock()
	if remaining >= 1100 {
		t.Fatalf("expected idle bucket eviction, still have %d buckets", remaining)
	}
}
