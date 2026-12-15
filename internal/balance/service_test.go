package balance

import (
	"context"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	finlakev1 "github.com/boykush/finlake/gen/finlake/v1"
	"github.com/boykush/finlake/internal/ledger"
	"github.com/boykush/finlake/internal/ledger/ledgertest"
	"github.com/boykush/finlake/internal/month"
)

// サンプルの明細（ledgertest）の収支:
//
//	2026-09-01 +300000、09-03 -3200、09-05 -8000（振替・計算対象外は入らない）
//	2026-10-02 -4000
func newService(t *testing.T) *Service {
	t.Helper()
	l := ledgertest.Lake(t)
	s := NewService(l, ledger.NewStore(l))
	s.now = func() time.Time { return time.Date(2026, 12, 15, 9, 0, 0, 0, month.JST) }
	return s
}

func record(t *testing.T, s *Service, date string, amount int64) *finlakev1.RecordBalanceResponse {
	t.Helper()
	res, err := s.RecordBalance(context.Background(), connect.NewRequest(&finlakev1.RecordBalanceRequest{Date: date, Amount: amount}))
	if err != nil {
		t.Fatal(err)
	}
	return res.Msg
}

func get(s *Service, date *string) (*finlakev1.GetBalanceResponse, error) {
	res, err := s.GetBalance(context.Background(), connect.NewRequest(&finlakev1.GetBalanceRequest{Date: date}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func TestBalance(t *testing.T) {
	s := newService(t)
	ctx := context.Background()

	if _, err := get(s, nil); connect.CodeOf(err) != connect.CodeFailedPrecondition {
		t.Fatalf("get before any record: err = %v", err)
	}

	// 最初の記録には見積もりが無い。
	first := record(t, s, "2026-08-31", 1_000_000)
	if first.Estimated != nil || first.Previous != nil || first.GetReplaced() {
		t.Errorf("first record = %+v", first)
	}

	// 既定では、記録と明細のうち新しい方の日付（10-02）まで足す。
	got, err := get(s, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got.GetBalance() != 1_000_000+300_000-3_200-8_000-4_000 || got.GetAsOf() != "2026-10-02" ||
		got.GetBase().GetDate() != "2026-08-31" || got.GetIncome() != 300_000 || got.GetExpense() != 15_200 ||
		got.GetCount() != 4 || got.GetTransactionsThrough() != "2026-10-02" {
		t.Errorf("balance = %+v", got)
	}

	// 日付を指定すると、その日までを足す。記録した日の明細はもう残高に入っているので足さない。
	if got, err := get(s, new("2026-09-03")); err != nil || got.GetBalance() != 1_000_000+300_000-3_200 {
		t.Errorf("balance on 09-03 = %+v, err = %v", got, err)
	}

	// ずれた残高を記録し直すと、見積もりとの差が返り、その後の見積もりはそこから数える。
	fix := record(t, s, "2026-09-30", 1_280_000)
	if fix.GetEstimated() != 1_288_800 || fix.GetDifference() != -8_800 || fix.GetPrevious().GetDate() != "2026-08-31" {
		t.Errorf("record = %+v", fix)
	}
	if got, err := get(s, nil); err != nil || got.GetBalance() != 1_276_000 || got.GetBase().GetDate() != "2026-09-30" {
		t.Errorf("balance after the fix = %+v, err = %v", got, err)
	}

	// 明細より後の日付の記録は、そのまま今の残高になる。
	record(t, s, "2026-12-14", 1_500_000)
	if got, err := get(s, nil); err != nil || got.GetBalance() != 1_500_000 || got.GetAsOf() != "2026-12-14" || got.GetNet() != 0 {
		t.Errorf("balance after the latest record = %+v, err = %v", got, err)
	}

	// 同じ日に記録し直すと置き換える。
	memo := "銀行2つと証券"
	res, err := s.RecordBalance(ctx, connect.NewRequest(&finlakev1.RecordBalanceRequest{Date: "2026-09-30", Amount: 1_281_000, Memo: &memo}))
	if err != nil || !res.Msg.GetReplaced() {
		t.Fatalf("re-record = %+v, err = %v", res, err)
	}
	list, err := s.ListBalances(ctx, connect.NewRequest(&finlakev1.ListBalancesRequest{}))
	if err != nil {
		t.Fatal(err)
	}
	var dates []string
	for _, r := range list.Msg.GetRecords() {
		dates = append(dates, r.GetDate())
	}
	if strings.Join(dates, ",") != "2026-12-14,2026-09-30,2026-08-31" || list.Msg.GetRecords()[1].GetAmount() != 1_281_000 || list.Msg.GetRecords()[1].GetMemo() != memo {
		t.Errorf("records = %+v", list.Msg.GetRecords())
	}

	// 一番古い記録より前は見積もれない。
	if _, err := get(s, new("2026-08-01")); connect.CodeOf(err) != connect.CodeNotFound {
		t.Errorf("balance before the oldest record: err = %v", err)
	}
}

func TestRecordBalanceRejects(t *testing.T) {
	s := newService(t)
	for _, date := range []string{"2026-12-16", "2026/12/01", ""} {
		_, err := s.RecordBalance(context.Background(), connect.NewRequest(&finlakev1.RecordBalanceRequest{Date: date, Amount: 1}))
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("date %q: err = %v", date, err)
		}
	}
}
