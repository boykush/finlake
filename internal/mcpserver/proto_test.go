package mcpserver

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestToolsComeFromProto は、tool の名前・説明・入出力の形が proto から来ていることを確かめる。
func TestToolsComeFromProto(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewServer(Handler(newServer(t, Config{})))
	defer srv.Close()
	cs := connectHTTP(t, srv.URL+"/mcp")

	if got := cs.InitializeResult().Instructions; !strings.Contains(got, "振替") || !strings.Contains(got, "CSV をデータレイク") || !strings.Contains(got, "最後に記録した残高") {
		t.Errorf("instructions = %q", got)
	}

	list, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var listTransactions *mcp.Tool
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
		// 書く tool だけが読み取り専用でなく、何度呼んでも同じになる（idempotency_level から）。
		writes := tool.Name == "record_balance" || tool.Name == "upload_moneyforward_csv"
		if tool.Description == "" || tool.Annotations == nil || tool.Annotations.ReadOnlyHint == writes || tool.Annotations.IdempotentHint != writes {
			t.Errorf("tool %s = %+v", tool.Name, tool)
		}
		if tool.Name == "list_transactions" {
			listTransactions = tool
		}
	}
	slices.Sort(names)
	if want := []string{"aggregate_transactions", "get_balance", "get_monthly_summary", "list_balances", "list_months", "list_transactions", "record_balance", "upload_moneyforward_csv"}; !slices.Equal(names, want) {
		t.Fatalf("tools = %v, want %v", names, want)
	}
	schema, _ := json.Marshal(listTransactions.InputSchema)
	for _, want := range []string{`"description":"対象月（YYYY-MM）。from / to と合わせては使えない"`, `"limit":{"description":"最大件数（既定 200、上限 1000）","type":"integer"}`} {
		if !strings.Contains(string(schema), want) {
			t.Errorf("input schema = %s, want %s", schema, want)
		}
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_transactions", Arguments: map[string]any{"month": "2026-09", "keyword": "買い出し"}})
	if err != nil || res.IsError {
		t.Fatalf("list_transactions: res = %+v, err = %v", res, err)
	}
	// 金額は数のまま、未設定の optional（ここでは無い）は出さず、キーは proto の項目名。
	out, _ := json.Marshal(res.StructuredContent)
	if want := `{"transactions":[{"account":"カード","amount":-3200,"category":"食費","date":"2026-09-03","description":"スーパー","id":"a2","kind":"expense","memo":"週末の買い出し","subcategory":"食料品"}]}`; string(out) != want {
		t.Errorf("structured content = %s, want %s", out, want)
	}

	// 表の行の金額の列と、入れ子の stats も数のまま出る。
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "aggregate_transactions", Arguments: map[string]any{"group_by": []string{"month", "category"}, "from": "2026-09", "to": "2026-10", "categories": []string{"食費"}}})
	if err != nil || res.IsError {
		t.Fatalf("aggregate_transactions: res = %+v, err = %v", res, err)
	}
	out, _ = json.Marshal(res.StructuredContent)
	if want := `"rows":[{"amounts":[3200,4000],"category":"食費","count":2,"stats":{"max":4000,"median":3600,"min":3200},"total":7200}]`; !strings.Contains(string(out), want) {
		t.Errorf("structured content = %s, want %s", out, want)
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "list_transactions", Arguments: map[string]any{"month": "2026-09", "unknown": 1}})
	if err != nil || !res.IsError {
		t.Errorf("unknown argument: res = %+v, err = %v", res, err)
	}
}
