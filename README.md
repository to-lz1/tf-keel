# tf-keel

`terraform show -json` の Plan JSON を読み、`.tf` 内の **リテラル値** を実環境の値（`change.before`）に書き換える Drift 自動修正 CLI。

plan 実行・`terraform fmt`・commit・PR 作成は行いません（CI の後続ステップに委譲）。

## Build

```sh
go build -o bin/tf-keel .
```

## Usage

```sh
tf-keel -plan plan.json [-dir .] [-dry-run]
```

| Exit | 意味 |
|---|---|
| 0 | Drift なし / すべて修正 |
| 1 | 実行エラー（JSON パース、ファイル I/O、.tf 構文エラー） |
| 2 | 一部 Drift を安全のためスキップ（要レビュー） |

## サンプル

```sh
# 差分とサマリーのみ表示（書き換えなし）
./bin/tf-keel -plan examples/sample_plan.json -dir examples -dry-run

# 実際に書き換え（作業コピーで試す）
cp -r examples /tmp/keel-demo
./bin/tf-keel -plan examples/sample_plan.json -dir /tmp/keel-demo; echo "exit=$?"
```

## CI での利用例

```sh
terraform plan -out=tfplan
terraform show -json tfplan > plan.json
set +e; tf-keel -plan plan.json -dir . > summary.md; rc=$?; set -e
[ "$rc" -eq 1 ] && exit 1
terraform fmt
# git commit / PR 作成 (summary.md を PR 本文に)、rc=2 ならレビュー依頼ラベル付与
```

## 書き換え対象 / スキップ条件

対象: `mode = managed` かつ `actions` に `update` を含むリソースのトップレベル属性で、`before != after` のもの。
`after_unknown` が true の属性（computed 値）は Drift ではないため無視。

| スキップ理由 | 条件 |
|---|---|
| `resource inside module (...)` | `module_address` あり |
| `count/for_each resource` | plan に `index` あり、または block に `count`/`for_each` |
| `resource block not found in -dir` | 該当 `resource` ブロックなし |
| `resource block defined in N places` | 複数ファイルで定義（override 等） |
| `sensitive attribute` | `before_sensitive`/`after_sensitive` が true（値はレポートにも出さない） |
| `nested block` | 同名のサブブロック / `dynamic` ブロック |
| `attribute not explicitly defined in .tf` | 属性が未記述（デフォルト値からの Drift） |
| `null value in plan` | before / after が null |
| `expression/...` | `var.*`・`local.*`・リソース参照・関数・補間・条件式など |
| `list/map contains non-literal ...` | コレクション内に式やネスト値 |
| `actual value is a nested/complex structure` | 実環境値がネスト構造 |
| `shape mismatch` | .tf はスカラーだが実値はリスト、等 |

## 構成

```
main.go                     CLI・終了コード・dry-run diff 出力
internal/plan/              Plan JSON 解析・Drift 抽出（json.Number で精度保持）
internal/ctyconv/           interface{} → cty.Value 変換、形状判定、数値考慮の等価比較
internal/rewriter/          .tf 探索・リテラル判定（hclsyntax で再パース）・hclwrite 書き換え・原子的保存
internal/report/            Markdown サマリー
internal/diff/              dry-run 用 unified diff
examples/                   sample.tf / sample_plan.json
```
