// Package balance は実際の残高（貯蓄額）の記録を持ち、「最後に記録した残高 + その後の収支」で残高を
// 見積もる。finlake.v1.BalanceService として配る。
package balance

import (
	"context"
	"fmt"
	"slices"
	"time"

	"connectrpc.com/connect"

	finlakev1 "github.com/boykush/finlake/gen/finlake/v1"
	"github.com/boykush/finlake/gen/finlake/v1/finlakev1connect"
	"github.com/boykush/finlake/internal/lake"
	"github.com/boykush/finlake/internal/ledger"
	"github.com/boykush/finlake/internal/month"
)

// Service は finlake.v1.BalanceService の実装。記録は lake の product/balances/ に日ごとの CSV で置き、
// 収支は store の明細から引く。
type Service struct {
	lake  *lake.Lake
	store *ledger.Store
	now   func() time.Time
}

var _ finlakev1connect.BalanceServiceHandler = (*Service)(nil)

// NewService は l に記録を置き、store の明細で見積もる Service を返す。
func NewService(l *lake.Lake, store *ledger.Store) *Service {
	return &Service{lake: l, store: store, now: time.Now}
}

func invalid(format string, args ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, args...))
}

func checkDate(name, d string) error {
	if _, err := time.Parse(time.DateOnly, d); err != nil {
		return invalid("%s must be YYYY-MM-DD: %q", name, d)
	}
	return nil
}

func (s *Service) RecordBalance(ctx context.Context, req *connect.Request[finlakev1.RecordBalanceRequest]) (*connect.Response[finlakev1.RecordBalanceResponse], error) {
	in := req.Msg
	if err := checkDate("date", in.GetDate()); err != nil {
		return nil, err
	}
	// 日付は文字列のまま比べられる（YYYY-MM-DD）。家計の日付は JST で数える。
	if today := s.now().In(month.JST).Format(time.DateOnly); in.GetDate() > today {
		return nil, invalid("date %s is in the future (today is %s)", in.GetDate(), today)
	}

	records, err := s.records(ctx)
	if err != nil {
		return nil, err
	}
	res := &finlakev1.RecordBalanceResponse{
		Record:   &finlakev1.BalanceRecord{Date: in.GetDate(), Amount: in.GetAmount(), Memo: in.Memo},
		Replaced: slices.ContainsFunc(records, func(r *finlakev1.BalanceRecord) bool { return r.GetDate() == in.GetDate() }),
	}
	// 記録する前に、前の記録からこの日を見積もっておく。ずれがどれだけあったかを返すため。
	if prev := baseOf(records, in.GetDate(), false); prev != nil {
		net, err := s.store.NetBetween(ctx, prev.GetDate(), in.GetDate())
		if err != nil {
			return nil, err
		}
		estimated := prev.GetAmount() + net.Net
		difference := in.GetAmount() - estimated
		res.Previous, res.Estimated, res.Difference = prev, &estimated, &difference
	}

	if err := s.write(ctx, res.GetRecord()); err != nil {
		return nil, err
	}
	return connect.NewResponse(res), nil
}

func (s *Service) GetBalance(ctx context.Context, req *connect.Request[finlakev1.GetBalanceRequest]) (*connect.Response[finlakev1.GetBalanceResponse], error) {
	in := req.Msg
	if in.Date != nil {
		if err := checkDate("date", in.GetDate()); err != nil {
			return nil, err
		}
	}
	records, err := s.records(ctx)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, connect.NewError(connect.CodeFailedPrecondition, fmt.Errorf("no balance is recorded yet; record one first"))
	}
	last, err := s.store.LastDate(ctx)
	if err != nil {
		return nil, err
	}

	asOf := in.GetDate()
	if in.Date == nil {
		asOf = max(records[0].GetDate(), last)
	}
	base := baseOf(records, asOf, true)
	if base == nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("no balance is recorded on or before %s; the oldest is %s", asOf, records[len(records)-1].GetDate()))
	}
	net, err := s.store.NetBetween(ctx, base.GetDate(), asOf)
	if err != nil {
		return nil, err
	}
	res := &finlakev1.GetBalanceResponse{
		Balance: base.GetAmount() + net.Net,
		AsOf:    asOf,
		Base:    base,
		Income:  net.Income,
		Expense: net.Expense,
		Net:     net.Net,
		Count:   net.Count,
	}
	if last != "" {
		res.TransactionsThrough = &last
	}
	return connect.NewResponse(res), nil
}

func (s *Service) ListBalances(ctx context.Context, _ *connect.Request[finlakev1.ListBalancesRequest]) (*connect.Response[finlakev1.ListBalancesResponse], error) {
	records, err := s.records(ctx)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(&finlakev1.ListBalancesResponse{Records: records}), nil
}

// baseOf は records（新しい順）のうち、date 以前（inclusive が偽なら date より前）で最後の記録を返す。
func baseOf(records []*finlakev1.BalanceRecord, date string, inclusive bool) *finlakev1.BalanceRecord {
	for _, r := range records {
		if r.GetDate() < date || (inclusive && r.GetDate() == date) {
			return r
		}
	}
	return nil
}

// records は記録した残高を日付の新しい順に返す。
func (s *Service) records(ctx context.Context) ([]*finlakev1.BalanceRecord, error) {
	glob := s.lake.BalancesGlob()
	files, err := s.lake.Modified(ctx, glob)
	if err != nil || len(files) == 0 {
		return nil, err
	}
	rows, err := s.lake.DB.QueryContext(ctx, `
SELECT date, amount, memo
FROM read_csv(`+lake.Quote(glob)+`, header = true,
  columns = {'date': 'DATE', 'amount': 'BIGINT', 'memo': 'VARCHAR', 'recorded_at': 'VARCHAR'})
ORDER BY date DESC`)
	if err != nil {
		return nil, fmt.Errorf("read the balances: %w", err)
	}
	defer rows.Close()
	var out []*finlakev1.BalanceRecord
	for rows.Next() {
		r := &finlakev1.BalanceRecord{}
		var date time.Time
		if err := rows.Scan(&date, &r.Amount, &r.Memo); err != nil {
			return nil, err
		}
		r.Date = date.Format(time.DateOnly)
		out = append(out, r)
	}
	return out, rows.Err()
}

// write は r をその日の CSV に書く。同じ日のものがあれば上書きする。
func (s *Service) write(ctx context.Context, r *finlakev1.BalanceRecord) error {
	dst := s.lake.Balance(r.GetDate())
	if err := s.lake.PrepareWrite(dst); err != nil {
		return err
	}
	q := `COPY (SELECT ?::DATE AS date, ?::BIGINT AS amount, ?::VARCHAR AS memo, ?::VARCHAR AS recorded_at)
TO ` + lake.Quote(dst) + ` (FORMAT csv, HEADER true)`
	if _, err := s.lake.DB.ExecContext(ctx, q, r.GetDate(), r.GetAmount(), r.Memo, s.now().UTC().Format(time.RFC3339)); err != nil {
		return fmt.Errorf("write %s: %w", dst, err)
	}
	return nil
}
