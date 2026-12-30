package cmd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/linanwx/nagobot/config"
	"github.com/linanwx/nagobot/monitor"
)

// The balance response names no currency, so each site's checker must carry its own.
func TestMoonshotBalanceCurrencyPerSite(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"available_balance":3,"voucher_balance":1,"cash_balance":2},"status":true}`))
	}))
	defer srv.Close()

	want := map[string]struct {
		currency string
		low      bool
	}{
		"moonshot-cn":     {"CNY", true},
		"moonshot-global": {"USD", false},
	}
	seen := 0
	for _, checker := range buildBalanceCheckers(&config.Config{}, t.TempDir()) {
		mb, ok := checker.(*monitor.MoonshotBalance)
		if !ok {
			continue
		}
		seen++
		mb.Base = srv.URL
		mb.KeyFn = func() string { return "test-key" }
		info, err := mb.Check(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		w := want[mb.Name]
		if len(info.Balances) != 1 || info.Balances[0].Currency != w.currency || info.Balances[0].Balance != 3 {
			t.Errorf("%s: balances = %+v, want 3 %s", mb.Name, info.Balances, w.currency)
		}
		if info.IsLow() != w.low {
			t.Errorf("%s: IsLow = %v, want %v", mb.Name, info.IsLow(), w.low)
		}
	}
	if seen != len(want) {
		t.Fatalf("found %d Moonshot checkers, want %d", seen, len(want))
	}
}
