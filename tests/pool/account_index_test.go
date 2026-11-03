package tests

import (
	"testing"

	"gemrelay/internal/pool"
	"gemrelay/tests/testutil"
)

func TestAccountIndicesPersistIndependently(t *testing.T) {
	testutil.ResetState(t)
	for _, index := range []int{0, 1} {
		id, err := pool.AccountAdd("shared-cookie", "SAPISID=shared; SID=x", "", index)
		if err != nil {
			t.Fatal(err)
		}
		if got := pool.AccountByID(id); got == nil || got.AuthUser != index {
			t.Fatalf("saved account index = %+v, want %d", got, index)
		}
	}
	items := pool.AccountList()
	if len(items) != 2 || items[0].AuthUser != 0 || items[1].AuthUser != 1 {
		t.Fatalf("account list lost indices: %+v", items)
	}
	for _, index := range []int{0, 1} {
		got, ok := pool.PickCookieAccountExcept(nil)
		if !ok || got.AuthUser != index {
			t.Fatalf("selected account = %+v, want index %d", got, index)
		}
	}
	for _, index := range []int{-1, 10} {
		if _, err := pool.AccountAdd("invalid", "SAPISID=shared", "", index); err == nil {
			t.Fatalf("invalid account index %d accepted", index)
		}
	}
	if got := pool.AccountList(); len(got) != 2 {
		t.Fatalf("rejected input changed account list: %+v", got)
	}
}
