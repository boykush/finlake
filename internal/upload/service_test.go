package upload

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	finlakev1 "github.com/boykush/finlake/gen/finlake/v1"
	"github.com/boykush/finlake/internal/lake"
	"github.com/boykush/finlake/internal/month"
	"github.com/boykush/finlake/internal/transform"
)

// nov はマネーフォワード ME が出すままの形（CRLF、メモに改行と区切り）の CSV。
const nov = "\"計算対象\",\"日付\",\"内容\",\"金額（円）\",\"保有金融機関\",\"大項目\",\"中項目\",\"メモ\",\"振替\",\"ID\"\r\n" +
	"\"1\",\"2026/11/25\",\"給与\",\"300000\",\"銀行\",\"収入\",\"給与\",\"\",\"0\",\"c1\"\r\n" +
	"\"1\",\"2026/11/03\",\"スーパー\",\"-3200\",\"カード\",\"食費\",\"食料品\",\"週末の\r\n買い出し, 2回\",\"0\",\"c2\"\r\n"

var november = month.Month{Year: 2026, Month: time.November}

func newService(t *testing.T) (*Service, *lake.Lake) {
	t.Helper()
	l, err := lake.Open(context.Background(), lake.Config{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return NewService(l), l
}

func call(s *Service, csv string, m *string) (*finlakev1.UploadMoneyforwardCsvResponse, error) {
	res, err := s.UploadMoneyforwardCsv(context.Background(), connect.NewRequest(&finlakev1.UploadMoneyforwardCsvRequest{Csv: csv, Month: m}))
	if err != nil {
		return nil, err
	}
	return res.Msg, nil
}

func TestUpload(t *testing.T) {
	s, l := newService(t)
	ctx := context.Background()

	got, err := call(s, nov, new("2026-11"))
	if err != nil {
		t.Fatal(err)
	}
	if got.GetMonth() != "2026-11" || got.GetRows() != 2 || got.GetReplaced() {
		t.Errorf("response = %+v", got)
	}
	// 受け取った中身をそのまま置く。
	body, err := os.ReadFile(l.RawUpload(november))
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != nov {
		t.Errorf("placed %q, want %q", body, nov)
	}

	// 置いた月は sync が変換する月になり、そのまま変換できる。
	pending, err := transform.Pending(ctx, l)
	if err != nil || len(pending) != 1 || pending[0] != november {
		t.Fatalf("pending = %v, err = %v", pending, err)
	}
	if n, _, err := transform.Run(ctx, l, november); err != nil || n != 2 {
		t.Fatalf("transform: n = %d, err = %v", n, err)
	}

	// 同じ月をもう一度置くと置き換える。
	again := strings.Replace(nov, "300000", "310000", 1)
	got, err = call(s, again, nil)
	if err != nil || !got.GetReplaced() {
		t.Fatalf("response = %+v, err = %v", got, err)
	}
	if body, _ := os.ReadFile(l.RawUpload(november)); string(body) != again {
		t.Errorf("placed %q, want %q", body, again)
	}
}

func TestUploadRejects(t *testing.T) {
	header := `"計算対象","日付","内容","金額（円）","保有金融機関","大項目","中項目","メモ","振替","ID"` + "\n"
	for _, tc := range []struct {
		name  string
		csv   string
		month *string
		want  string
	}{
		{name: "not a csv of Money Forward ME", csv: "a,b\n1,2\n", want: "unexpected csv header"},
		{name: "no transactions", csv: header, want: "exactly one month, got []"},
		{name: "two months", csv: nov + `"1","2026/12/01","スーパー","-100","カード","食費","食料品","","0","d1"` + "\n", want: "exactly one month, got [2026-11 2026-12]"},
		{name: "another month than asked", csv: nov, month: new("2026-10"), want: "holds transactions of 2026-11, not 2026-10"},
		{name: "invalid month", csv: nov, month: new("previous"), want: "month must be YYYY-MM"},
		{name: "too large", csv: header + strings.Repeat("x", MaxSize), want: "too large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, l := newService(t)
			_, err := call(s, tc.csv, tc.month)
			if connect.CodeOf(err) != connect.CodeInvalidArgument || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want invalid argument with %q", err, tc.want)
			}
			if files, _ := l.Modified(context.Background(), l.RawGlobAll()); len(files) != 0 {
				t.Errorf("placed %v", files)
			}
		})
	}
}

// 手で置いた CSV がある月には置かない。置くと月に2つになり、transform が断る。
func TestUploadKeepsHandPlacedCSV(t *testing.T) {
	s, l := newService(t)
	hand := l.Path("raw", "moneyforward", "month=2026-11", "収入・支出詳細_2026-11-01_2026-11-30.csv")
	if err := l.WriteFile(context.Background(), hand, []byte(nov)); err != nil {
		t.Fatal(err)
	}

	_, err := call(s, nov, nil)
	var ce *connect.Error
	if !errors.As(err, &ce) || ce.Code() != connect.CodeFailedPrecondition || !strings.Contains(err.Error(), "収入・支出詳細_2026-11-01_2026-11-30.csv") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(l.RawUpload(november)); !os.IsNotExist(err) {
		t.Errorf("placed the upload: %v", err)
	}
}
