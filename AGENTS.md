# AGENTS.md

このリポジトリで作業するエージェント共通の指示。Claude Code も Codex も本ファイルを直接読む。

## プロジェクト概要

[README.md](README.md) を参照。

## 言語

- コミットメッセージ: 英語
- コミュニケーション・ドキュメント・コメント: 日本語

## Git

トランクベース開発。main へは短いブランチから PR で入れる（直接の push は ruleset が止める）。

この repo が出すのはイメージ（`ghcr.io/boykush/finlake`）まで。k8s のマニフェスト・Secret・公開ホスト名は
[boykush/infrastructure-as-code](https://github.com/boykush/infrastructure-as-code) が持つので、ここには置かない。
`sync`・`mcp` の環境変数や引数を変えたら、iac 側の manifest も合わせて変える必要がある（README の「デプロイ」）。

## mise

ツールの版と検査は `.mise.toml` に置く。版は `latest` を使わず具体的に書く。

エージェントのシェルでは `mise exec` 経由で実行する。

```bash
mise exec -- go test ./...
mise run check   # Go・proto の検査。CI と同じもの
```

push の前に `mise run check` を通す。

## 配信の I/F

MCP の tool は `proto/` から作る。I/F を変えるときは proto を直して `mise run gen` を流し、生成物
（`gen/`、`docs/`、`internal/mcpserver/descriptor.binpb`）も一緒に commit する。生成物は手で直さない。

proto のコメントは MCP の tool の説明としてそのまま利用側のエージェントに届く。

## データ

- 明細の変換は `internal/transform/transactions.sql`（DuckDB の SQL）にある。product の列を変えたら配信の
  クエリ（`internal/ledger/store.go`）とテストのサンプル CSV も合わせる
- 実データ（マネーフォワードの CSV、Parquet）やトークンを commit しない。手元のデータレイクは
  `.data/`（gitignore 済み）
- `mise run r2 -- <サブコマンド>` は本番の R2 に向く。書く `transform` / `sync` は頼まれたときだけ流し、
  試すときは `.data/` に向く `transform` / `sync` を使う
