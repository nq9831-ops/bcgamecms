package deposit

import (
	"context"
	"errors"
	"testing"
)

// stubAdapter implements Adapter for sweep tests. errs wins over results so a
// single stub can simulate partial channel outages.
type stubAdapter struct {
	results map[string]QueryResult // key = orderID
	errs    map[string]error       // key = orderID
	queries int
}

func (a *stubAdapter) QueryOrder(ctx context.Context, channelID, orderID string) (QueryResult, error) {
	a.queries++
	if err := a.errs[orderID]; err != nil {
		return QueryResult{}, err
	}
	return a.results[orderID], nil
}

func TestSweepPaidCreditsOrder(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, err := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	if err != nil {
		t.Fatalf("create order: %v", err)
	}

	adapters := map[string]Adapter{
		"ch1": &stubAdapter{results: map[string]QueryResult{
			orderID: {State: ChannelOrderPaid, ChannelOrderID: "ch-1", PaidMinor: 1000},
		}},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if stats.Scanned != 1 || stats.Paid != 1 || stats.Errors != 0 {
		t.Fatalf("stats = %+v, want scanned=1 paid=1 errors=0", stats)
	}

	var status int16
	var channelOrderID *string
	if err := s.pool.QueryRow(ctx,
		`SELECT status, channel_order_id FROM deposit_orders WHERE id = $1`, orderID).
		Scan(&status, &channelOrderID); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 4 {
		t.Fatalf("order status = %d, want 4 (已入账)", status)
	}
	if channelOrderID == nil || *channelOrderID != "ch-1" {
		t.Fatalf("channel_order_id = %v, want ch-1", channelOrderID)
	}

	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	av, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 1000 {
		t.Fatalf("wallet available = %d, want 1000", av)
	}

	// Credited orders leave the sweep set (status 4 is not open).
	stats, err = s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("second sweep: %v", err)
	}
	if stats.Scanned != 0 || stats.Paid != 0 {
		t.Fatalf("second sweep stats = %+v, want scanned=0 paid=0", stats)
	}
}

func TestSweepPaidMismatchParksAndRecordsDiff(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	adapters := map[string]Adapter{
		"ch1": &stubAdapter{results: map[string]QueryResult{
			orderID: {State: ChannelOrderPaid, ChannelOrderID: "ch-1", PaidMinor: 999},
		}},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err == nil {
		t.Fatal("mismatched paid amount must be reported")
	}
	if stats.Paid != 0 || stats.Errors != 1 {
		t.Fatalf("stats = %+v, want paid=0 errors=1", stats)
	}

	var status int16
	if err := s.pool.QueryRow(ctx,
		`SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 7 {
		t.Fatalf("order status = %d, want 7 (挂账)", status)
	}

	var typ int16
	var platform, channel int64
	if err := s.pool.QueryRow(ctx,
		`SELECT type, platform_minor, channel_minor FROM deposit_diffs WHERE order_id = $1`, orderID).
		Scan(&typ, &platform, &channel); err != nil {
		t.Fatalf("query diff: %v", err)
	}
	if typ != DiffTypeAmountMismatch || platform != 1000 || channel != 999 {
		t.Fatalf("diff = %d/%d/%d, want 1/1000/999 (金额不符)", typ, platform, channel)
	}
}

func TestSweepFailedClosesOrder(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	adapters := map[string]Adapter{
		"ch1": &stubAdapter{results: map[string]QueryResult{
			orderID: {State: ChannelOrderFailed},
		}},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if stats.Closed != 1 || stats.Errors != 0 {
		t.Fatalf("stats = %+v, want closed=1 errors=0", stats)
	}

	var status int16
	if err := s.pool.QueryRow(ctx,
		`SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 6 {
		t.Fatalf("order status = %d, want 6 (关闭)", status)
	}
}

func TestSweepAdapterErrorContinues(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	order1, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	order2, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 2000, "key-2")
	adapters := map[string]Adapter{
		"ch1": &stubAdapter{
			results: map[string]QueryResult{
				order2: {State: ChannelOrderPaid, ChannelOrderID: "ch-2", PaidMinor: 2000},
			},
			errs: map[string]error{order1: errors.New("channel timeout")},
		},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err == nil {
		t.Fatal("adapter error must be surfaced in the returned error")
	}
	if stats.Errors != 1 || stats.Paid != 1 || stats.Scanned != 2 {
		t.Fatalf("stats = %+v, want scanned=2 paid=1 errors=1", stats)
	}

	// The failed query leaves order1 untouched for the next sweep.
	var status int16
	if err := s.pool.QueryRow(ctx,
		`SELECT status FROM deposit_orders WHERE id = $1`, order1).Scan(&status); err != nil {
		t.Fatalf("query order1: %v", err)
	}
	if status != 1 {
		t.Fatalf("order1 status = %d, want 1 (unchanged)", status)
	}

	// The healthy order in the same batch was still credited.
	if err := s.pool.QueryRow(ctx,
		`SELECT status FROM deposit_orders WHERE id = $1`, order2).Scan(&status); err != nil {
		t.Fatalf("query order2: %v", err)
	}
	if status != 4 {
		t.Fatalf("order2 status = %d, want 4 (credited despite order1 failing)", status)
	}
	walletID, err := lg.CreateAccount(ctx, "t1", "u1", "CNY")
	if err != nil {
		t.Fatalf("wallet: %v", err)
	}
	av, _, _, _, err := lg.GetBalance(ctx, walletID)
	if err != nil {
		t.Fatalf("balance: %v", err)
	}
	if av != 2000 {
		t.Fatalf("wallet available = %d, want 2000", av)
	}
}

func TestSweepMissingAdapterCountsError(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	stats, err := s.SweepOpenDeposits(ctx, lg, map[string]Adapter{}, 10)
	if err == nil {
		t.Fatal("missing adapter must be surfaced in the returned error")
	}
	if stats.Errors != 1 || stats.Paid != 0 {
		t.Fatalf("stats = %+v, want paid=0 errors=1", stats)
	}

	var status int16
	if err := s.pool.QueryRow(ctx,
		`SELECT status FROM deposit_orders WHERE id = $1`, orderID).Scan(&status); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if status != 1 {
		t.Fatalf("order status = %d, want 1 (unchanged)", status)
	}
}

func TestSweepPendingAndNotFoundKeepOrderOpen(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	order1, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	order2, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 2000, "key-2")
	adapters := map[string]Adapter{
		"ch1": &stubAdapter{results: map[string]QueryResult{
			order1: {State: ChannelOrderPending},
			order2: {State: ChannelOrderNotFound},
		}},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if stats.Pending != 2 || stats.Paid != 0 || stats.Closed != 0 {
		t.Fatalf("stats = %+v, want pending=2 paid=0 closed=0", stats)
	}

	for _, id := range []string{order1, order2} {
		var status int16
		if err := s.pool.QueryRow(ctx,
			`SELECT status FROM deposit_orders WHERE id = $1`, id).Scan(&status); err != nil {
			t.Fatalf("query order %s: %v", id, err)
		}
		if status != 1 {
			t.Fatalf("order %s status = %d, want 1 (left for next sweep)", id, status)
		}
	}
}

// When the adapter does not return a channel order id, the sweep synthesises
// "query:<order_id>" so the callback claim never stores an empty id (the
// unique index only covers non-null channel_order_id).
func TestSweepPaidSyntheticChannelOrderID(t *testing.T) {
	s, lg := setupDepositFull(t)
	ctx := context.Background()

	orderID, _ := s.CreateDepositOrder(ctx, "t1", "u1", "ch1", "CNY", 1000, "key-1")
	adapters := map[string]Adapter{
		"ch1": &stubAdapter{results: map[string]QueryResult{
			orderID: {State: ChannelOrderPaid, PaidMinor: 1000},
		}},
	}
	stats, err := s.SweepOpenDeposits(ctx, lg, adapters, 10)
	if err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if stats.Paid != 1 {
		t.Fatalf("stats = %+v, want paid=1", stats)
	}

	want := "query:" + orderID
	var channelOrderID *string
	if err := s.pool.QueryRow(ctx,
		`SELECT channel_order_id FROM deposit_orders WHERE id = $1`, orderID).Scan(&channelOrderID); err != nil {
		t.Fatalf("query order: %v", err)
	}
	if channelOrderID == nil || *channelOrderID != want {
		t.Fatalf("order channel_order_id = %v, want %q", channelOrderID, want)
	}

	var callbacks int
	if err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM payment_callbacks WHERE channel_order_id = $1`, want).Scan(&callbacks); err != nil {
		t.Fatalf("count callbacks: %v", err)
	}
	if callbacks != 1 {
		t.Fatalf("callbacks with synthetic id = %d, want 1", callbacks)
	}
}
