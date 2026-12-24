package common

import (
	"sync"
	"testing"
)

func TestNavigationResultIsPerRequestAndDenialWins(t *testing.T) {
	var none *Navigation
	DenyNavigation(t.Context())
	InvalidateNavigation(t.Context())
	parent, outer := ObserveNavigation(t.Context())
	child, inner := ObserveNavigation(parent)
	_, untapped := ObserveNavigation(parent)
	if none.Result() != "ok" || outer.Result() != "ok" {
		t.Fatal("unobserved or fresh action marked failed")
	}
	InvalidateNavigation(parent)
	var wg sync.WaitGroup
	for range 24 {
		wg.Go(func() { InvalidateNavigation(child) })
		wg.Go(func() { DenyNavigation(child) })
	}
	wg.Wait()
	InvalidateNavigation(child)
	if outer.Result() != "invalid" || inner.Result() != "denied" || untapped.Result() != "ok" {
		t.Fatal("outcome overwritten or leaked across requests")
	}
}
