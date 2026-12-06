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
terraform show -json tfplan > plan.json   # モジュール対応には init 済みの .terraform/modules が必要
set +e; tf-keel -plan plan.json -dir . > summary.md; rc=$?; set -e
[ "$rc" -eq 1 ] && exit 1
terraform fmt
# git commit / PR 作成 (summary.md を PR 本文に)、rc=2 ならレビュー依頼ラベル付与
```

## 書き換え対象 / スキップ条件

対象: `mode = managed` かつ `actions` に `update` を含むリソースのトップレベル属性で、`before != after` のもの。
`after_unknown` が true の属性（computed 値）は Drift ではないため無視。

### モジュール内のリソース

`terraform init` が生成する `.terraform/modules/modules.json`（`TF_DATA_DIR` を考慮）からモジュールのソースディレクトリを解決します。
対象はローカルパス（`./`・`../`）のモジュールのみで、`-dir` の外にあっても **`-dir` と同じ git リポジトリ内** なら書き換えます
（submodule は別リポジトリ扱い。`-dir` が git 管理外の場合は `-dir` 配下のみ）。

- **モジュール内のリテラル**: モジュールのコードを直接書き換える。
- **`attr = var.x`**: 呼び出し元 `module` ブロックの引数 `x = <リテラル>` を書き換える（1 段のみ）。

モジュールのコードや `module` ブロックは複数インスタンス（`count`/`for_each`、同じ source を指す別の module ブロック）で共有され得るため、
書き換えの影響を受ける **全インスタンスの実値（`before`）が書き込む値と一致する場合のみ** 修正します。
`var.x` の場合は、モジュール内の `var.x` の利用箇所がすべて「`count`/`for_each` なしの resource のトップレベル属性に `var.x` そのまま」であることも条件です。

`modules.json` がない場合、モジュール内のリソースはスキップし、レポート先頭に Warning を出します。

| スキップ理由 | 条件 |
|---|---|
| `resource inside module (...): modules.json not found` | `terraform init` 未実行 |
| `... not found in modules.json` / `modules.json is out of date ...` | `modules.json` に無い、または呼び出し元の `source` と `Dir` が不一致 |
| `non-local module ...` | registry / git 等のモジュール（およびその内部） |
| `plan is incomplete (-target?) ...` | plan JSON の `complete` が false / `errored` が true |
| `shared module code: ...` | 影響を受ける他インスタンスの実値が異なる、または作成・置換予定 |
| `var.x is not set by module "..." (variable default)` | 呼び出し元で引数未指定（`default` は書き換えない） |
| `argument x of module "...": ...` | 呼び出し元の引数がリテラルでない（多段の追跡はしない） |
| `var.x is also used in ...` | `locals`・`output`・ネストブロック・補間など、上記以外で `var.x` を利用 |
| `outside the git repository of -dir (...)` | 書き込み先が `-dir` のリポジトリ外（`-dir` が git 管理外なら `outside -dir ...`） |

### 共通

| スキップ理由 | 条件 |
|---|---|
| `count/for_each resource` | plan に `index` あり、または block に `count`/`for_each` |
| `resource block not found in -dir` | 該当 `resource` ブロックなし |
| `resource block defined in N places` | 複数ファイルで定義（override 等） |
| `file is a symlink` | 書き込み先 `.tf` がシンボリックリンク（解析には使うが書き換えない） |
| `sensitive attribute` | `before_sensitive`/`after_sensitive` が true（値はレポートにも出さない） |
| `nested block` | 同名のサブブロック / `dynamic` ブロック |
| `attribute not explicitly defined in .tf` | 属性が未記述（デフォルト値からの Drift） |
| `null value in plan` | before / after が null |
| `expression/...` | `var.*`（ルートモジュール、またはモジュール内で `var.x` 以外の形）・`local.*`・リソース参照・関数・補間・条件式など |
| `list/map contains non-literal ...` | コレクション内に式やネスト値 |
| `actual value is a nested/complex structure` | 実環境値がネスト構造 |
| `shape mismatch` | .tf はスカラーだが実値はリスト、等 |

## 構成

```
main.go                     CLI・終了コード・dry-run diff 出力
internal/plan/              Plan JSON 解析・Drift 抽出（json.Number で精度保持）・モジュールアドレス正規化
internal/modules/           .terraform/modules/modules.json の読み込み
internal/ctyconv/           interface{} → cty.Value 変換、形状判定、数値考慮の等価比較
internal/rewriter/          .tf 探索・リテラル判定（hclsyntax で再パース）・モジュール解決/共有チェック・hclwrite 書き換え・原子的保存
internal/report/            Markdown サマリー
internal/diff/              dry-run 用 unified diff
examples/                   sample.tf / sample_plan.json
```
