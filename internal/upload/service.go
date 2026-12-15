// Package upload はマネーフォワード ME の CSV を受け取り、データレイクの raw 層に置く。
// finlake.v1.UploadService として配る。
package upload

import (
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"maps"
	"path"
	"slices"
	"time"

	"connectrpc.com/connect"

	finlakev1 "github.com/boykush/finlake/gen/finlake/v1"
	"github.com/boykush/finlake/gen/finlake/v1/finlakev1connect"
	"github.com/boykush/finlake/internal/lake"
	"github.com/boykush/finlake/internal/moneyforward"
	"github.com/boykush/finlake/internal/month"
)

// MaxSize は受け取る CSV の上限（バイト）。ひと月の明細は数百行・数十 KB なので、桁違いのものは
// 取り違えとみなす。
const MaxSize = 5 << 20

// Service は finlake.v1.UploadService の実装。
type Service struct {
	lake *lake.Lake
}

var _ finlakev1connect.UploadServiceHandler = (*Service)(nil)

// NewService は l の raw 層に置く Service を返す。
func NewService(l *lake.Lake) *Service { return &Service{lake: l} }

func invalid(format string, args ...any) error {
	return connect.NewError(connect.CodeInvalidArgument, fmt.Errorf(format, args...))
}

// UploadMoneyforwardCsv は CSV を確かめ、明細の月の raw 層に置く。transform が断るもの（列の違い、
// 複数の月にまたがる明細、月に複数のファイル）はここで断り、raw 層に置かない。
func (s *Service) UploadMoneyforwardCsv(ctx context.Context, req *connect.Request[finlakev1.UploadMoneyforwardCsvRequest]) (*connect.Response[finlakev1.UploadMoneyforwardCsvResponse], error) {
	in := req.Msg
	if len(in.GetCsv()) > MaxSize {
		return nil, invalid("csv is too large: %d bytes (at most %d)", len(in.GetCsv()), MaxSize)
	}
	body, err := moneyforward.Normalize([]byte(in.GetCsv()))
	if err != nil {
		return nil, invalid("not a Money Forward ME csv: %w", err)
	}
	rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil {
		return nil, invalid("read csv: %w", err)
	}
	months, err := moneyforward.Months(body)
	if err != nil {
		return nil, invalid("%w", err)
	}
	if len(months) != 1 {
		return nil, invalid("the csv must hold transactions of exactly one month, got %v", months)
	}
	m := months[0]
	if in.Month != nil {
		want, err := time.Parse("2006-01", in.GetMonth())
		if err != nil {
			return nil, invalid("month must be YYYY-MM: %q", in.GetMonth())
		}
		if (month.Month{Year: want.Year(), Month: want.Month()}) != m {
			return nil, invalid("the csv holds transactions of %s, not %s", m, in.GetMonth())
		}
	}

	dst := s.lake.RawUpload(m)
	existing, err := s.lake.Modified(ctx, s.lake.RawGlob(m))
	if err != nil {
		return nil, err
	}
	_, replaced := existing[dst]
	delete(existing, dst)
	if len(existing) > 0 {
		// transform は月に CSV が1つでなければ断る。消すのは人に任せ、ここでは置かない。
		names := slices.Sorted(maps.Keys(existing))
		for i, n := range names {
			names[i] = path.Base(n)
		}
		return nil, connect.NewError(connect.CodeFailedPrecondition,
			fmt.Errorf("%s already has another csv %v placed by hand; remove it first", m, names))
	}

	if err := s.lake.WriteFile(ctx, dst, body); err != nil {
		return nil, err
	}
	return connect.NewResponse(&finlakev1.UploadMoneyforwardCsvResponse{
		Month:    m.String(),
		Rows:     int64(len(rows) - 1),
		Replaced: replaced,
	}), nil
}
