package mcpserver

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/boykush/finlake/internal/ledger"
	"github.com/boykush/finlake/internal/ledger/ledgertest"
	"github.com/boykush/finlake/internal/upload"
)

// newServer はサンプルの明細を引く MCP サーバーを返す。
func newServer(t *testing.T, cfg Config) *mcp.Server {
	t.Helper()
	l := ledgertest.Lake(t)
	s, err := NewServer(ledger.NewService(ledger.NewStore(l)), upload.NewService(l), "test", cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func post(t *testing.T, url, body string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(b)
}

func TestHandler(t *testing.T) {
	srv := httptest.NewServer(Handler(newServer(t, Config{})))
	defer srv.Close()

	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_monthly_summary","arguments":{"month":"2026-09"}}}`

	resp, body := post(t, srv.URL+"/mcp", call)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	if strings.Contains(body, `"isError":true`) || !strings.Contains(body, `"income":300000`) {
		t.Errorf("body = %s", body)
	}

	health, err := http.Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	health.Body.Close()
	if health.StatusCode != http.StatusOK {
		t.Errorf("healthz status = %d", health.StatusCode)
	}
}

// TestUploadTool は、CSV を tool の引数（文字列）で受け取って置けることを確かめる。
func TestUploadTool(t *testing.T) {
	srv := httptest.NewServer(Handler(newServer(t, Config{})))
	defer srv.Close()

	csv := `"計算対象","日付","内容","金額（円）","保有金融機関","大項目","中項目","メモ","振替","ID"
"1","2026/11/02","スーパー","-1000","カード","食費","食料品","","0","c1"
`
	args, _ := json.Marshal(map[string]string{"csv": csv})
	call := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"upload_moneyforward_csv","arguments":` + string(args) + `}}`

	resp, body := post(t, srv.URL+"/mcp", call)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %s", resp.StatusCode, body)
	}
	if strings.Contains(body, `"isError":true`) || !strings.Contains(body, `"structuredContent":{"month":"2026-11","replaced":false,"rows":1}`) {
		t.Errorf("body = %s", body)
	}
}
