# Finlake

お金まわりのデータ基盤。マネーフォワード ME の入出金明細を DuckDB でデータレイクに取り込み、整えた明細を
MCP サーバーで配る。主な利用先は [boykush/life](https://github.com/boykush/life) のエージェント。

```
マネーフォワード ME ──(mcp で渡す)──▶ raw 層 ──(transform)──▶ product 層 ──(mcp)──▶ life のエージェント
                                   CSV(Shift_JIS)            Parquet
                                  └──── Cloudflare R2（DuckDB httpfs で読み書き）────┘
```

## 構成

パイプラインと配信は1つの Go バイナリをサブコマンドで使い分ける。

| サブコマンド | 役割 |
| --- | --- |
| `finlake transform --month <月>` | raw 層の CSV を product の明細（Parquet）に変換する |
| `finlake sync [--dry-run]` | product が無いか、product より後に raw 層へ CSV が置かれた月をすべて変換する。無ければ何もしない |
| `finlake mcp --addr <host:port>` | product の明細と残高の見積もりを MCP（Streamable HTTP、`/mcp`）で配り、raw 層に置く CSV と残高の記録を受け取る |

`<月>` は `YYYY-MM`・`current`（既定）・`previous`。`current` / `previous` は JST で数える。同じ月を
流し直すと上書きするので、月の途中で何度流してもよい。

```
proto/                  配信の I/F（protobuf）。MCP の tool はここから作る
gen/                    proto から生成した Go（手で直さない）
docs/                   proto から生成した TechDocs（手で直さない）
cmd/finlake/            エントリポイント（サブコマンド）
internal/moneyforward/  マネーフォワード ME の CSV を読む（Shift_JIS → UTF-8、列の検証）
internal/lake/          DuckDB の接続とデータレイクのパス
internal/transform/     raw → product の変換（transactions.sql）
internal/ledger/        product の明細を引くクエリと、それを配る service
internal/upload/        受け取った CSV を確かめて raw 層に置く service
internal/balance/       実際の残高の記録と、それに収支を足した見積もり
internal/mcpserver/     MCP サーバー（service の RPC を tool として載せる）
```

### データレイク

ルート（`FINLAKE_LAKE_ROOT`）は `s3://<bucket>[/prefix]`（S3 互換。本番は Cloudflare R2）かローカルのディレクトリ。
どちらも同じ配置になる。

```
raw/moneyforward/month=YYYY-MM/<名前>.csv           マネーフォワードの CSV（月に1つ）
product/transactions/month=YYYY-MM/data.parquet     明細
product/balances/date=YYYY-MM-DD/balance.csv        MCP で記録した実際の残高（日に1つ）
```

raw 層の CSV は、MCP の `upload_moneyforward_csv` で受け取って `transactions.csv`（UTF-8）として置くか、
マネーフォワード ME の画面から落としたファイルをそのまま（名前も Shift_JIS も変えずに）手で置く。どちらも同じように
読む。`upload_moneyforward_csv` は transform と同じ確かめ（列、明細がすべて1つの月のものか）を置く前に行い、同じ
月に自分が置いたものは置き換えるが、手で置いた別の CSV がある月には置かない（月に2つになると変換できないため。
消すのは人が手で行う）。変換は、月のフォルダに CSV が
ちょうど1つあり、中の明細がすべてその月のものであることを確かめてから product を作る。

product の明細の列:

| 列 | 型 | 中身 |
| --- | --- | --- |
| `id` | VARCHAR | マネーフォワードの ID。重複は1件に寄せる |
| `date` | DATE | 日付 |
| `description` | VARCHAR | 内容 |
| `amount` | BIGINT | 金額（円）。収入が正、支出が負 |
| `account` / `category` / `subcategory` / `memo` | VARCHAR | 保有金融機関 / 大項目 / 中項目 / メモ |
| `is_target` / `is_transfer` | BOOLEAN | 計算対象 / 振替 |
| `kind` | VARCHAR | `income` / `expense` / `transfer`（振替）/ `excluded`（計算対象外）。収支に入るのは前の2つ |
| `month` | VARCHAR | パーティション（`YYYY-MM`）。読むときに hive partitioning で付く |

### 配信の I/F

MCP の tool は service（`proto/finlake/v1/` の `LedgerService`・`UploadService`・`BalanceService`）の RPC から出る。RPC を1つ足すと、
`internal/mcpserver/server.go` で載せた時点で tool として出る。tool の名前は RPC 名の snake_case、説明と引数・結果の
形は proto のコメントと message から作るので、どんな tool があるかは proto を読む。

proto を変えたら `mise run gen` で生成し直す（Go と、MCP が説明を読む記述子）。

MCP サーバーは自身では認証を持たない。家計は非公開の情報なので、必ず外側で絞る（「デプロイ」）。

### トレース

`mcp` は OpenTelemetry の標準の環境変数でトレースを有効にする。`OTEL_EXPORTER_OTLP_ENDPOINT`（または
`OTEL_EXPORTER_OTLP_TRACES_ENDPOINT`）があれば、MCP のリクエストごとの span を OTLP/HTTP で送る。無ければ何も
送らない。span の名前と属性は OpenTelemetry の
[MCP の semantic conventions](https://github.com/open-telemetry/semantic-conventions-genai/blob/main/docs/gen-ai/mcp.md)
に従い、service 名は `OTEL_SERVICE_NAME` から取る。呼び出し側が `params._meta` で trace context を渡せば、その
trace を続ける。

tool の引数（`gen_ai.tool.call.arguments`）とエラーの文面（status の description）は、
`OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT=true` のときだけ載る。conventions が引数を opt-in にしていて、
エラーの文面はその引数を引用するため。キーワードや `upload_moneyforward_csv` の CSV そのものなど家計の中身が引数に入るので、付けるのは送り先を自分だけに
閉じたときに限る。

[boykush/adr](https://github.com/boykush/adr) の MCP サーバー（`adi mcp`）と同じ作り。

### 残高

マネーフォワードの明細は収支しか持たないので、実際の貯蓄額（残高）は MCP の `record_balance` で日付つきで
記録する（その日の明細を反映した後の残高として扱う）。`get_balance` は、対象日以前で最後に記録した残高に、
その翌日から対象日までの収支（`income` と `expense`。振替・計算対象外は入らない）を足して見積もる。
見積もりが実際とずれたら、その日の残高を記録し直せば、そこから先はその記録から数える。`record_balance` は
前の記録からの見積もりと記録した残高との差も返す。同じ日付に記録し直すと置き換える。

## 環境変数

| 変数 | 使うサブコマンド | 中身 |
| --- | --- | --- |
| `FINLAKE_LAKE_ROOT` | すべて | データレイクのルート（`s3://finlake` など） |
| `FINLAKE_S3_ENDPOINT` | すべて（s3 のとき） | R2 なら `<account_id>.r2.cloudflarestorage.com` |
| `FINLAKE_S3_REGION` | すべて（s3 のとき） | R2 なら `auto` |
| `FINLAKE_S3_URL_STYLE` | すべて（s3 のとき） | `vhost`（既定）か `path`。R2 は `path` |
| `FINLAKE_S3_ACCESS_KEY_ID` / `FINLAKE_S3_SECRET_ACCESS_KEY` | すべて（s3 のとき） | R2 の API トークンのアクセスキー（secret） |
| `FINLAKE_DUCKDB_EXTENSION_DIRECTORY` | すべて | DuckDB 拡張の置き場。イメージが設定済みなので普段は触らない |
| `OTEL_EXPORTER_OTLP_ENDPOINT` / `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` | `mcp` | トレースの送り先（OTLP/HTTP）。無ければ送らない（「トレース」） |
| `OTEL_SERVICE_NAME` | `mcp` | span の service 名 |
| `OTEL_INSTRUMENTATION_GENAI_CAPTURE_MESSAGE_CONTENT` | `mcp` | `true` で tool の引数とエラーの文面を span に載せる |

## 取り込み

毎月、マネーフォワード ME から落とした CSV をチャットから MCP の `upload_moneyforward_csv` に渡して R2 に置き
（置き方は「データレイク」）、クラスタの `sync` を流して明細にする。置いた月は次の `sync` で明細になり、`mcp` は
それを5分以内に読み直す。毎月の進め方は利用側（boykush/life）の skill が持つ。

## デプロイ

この repo が出すのはイメージ `ghcr.io/boykush/finlake` まで（`.github/workflows/image.yml`）。`sync` と `mcp` を
これで動かす。k8s のマニフェスト・Secret・公開ホスト名・digest の追従は [boykush/infrastructure-as-code](https://github.com/boykush/infrastructure-as-code) が持つ。

iac 側で要るもの:

- `sync` の CronJob。いつ流すかと手での流し方は iac が持つ
- `mcp` の Deployment / Service（port 8080、probe は `/healthz`）と、Cloudflare Tunnel のホスト名
- Secret: R2 のトークン（Object Read & Write）。`sync` と `mcp` で同じものを使う（`mcp` も raw 層に CSV を書く）
- `mcp` の認証: 公開ホスト名に Cloudflare Access を掛け、クラスタ内からは経路上の Pod 以外を止める

公開エンドポイントは `https://finlake-mcp.boykush.com/mcp`。利用側（life）はこれを自分の `apm.yml` の
`dependencies.mcp` に宣言していて、クライアントの設定はそこから生成する。初回に `/mcp` から Access の
ログインを通す。

## 開発

[mise](https://mise.jdx.dev/) でツールとタスクを揃える。DuckDB を cgo でリンクするので C コンパイラが要る。

```bash
mise install
mise run check                          # Go・proto の検査（CI と同じ）

# 手元のパイプライン（データレイクは .data/。CSV は raw/moneyforward/month=YYYY-MM/ に手で置く）
mise run transform -- --month 2026-09
mise run sync -- --dry-run              # 変換が要る月を見るだけ
mise run mcp                            # 127.0.0.1:8080

mise run gen                            # proto を変えたら
```
