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

対象: `mode = managed` かつ `actions` に `update` を含むリソースの属性で、`before != after` のもの。
`after_unknown` が true の属性（computed 値）は Drift ではないため無視。

### ネストブロック

`root_block_device { ... }` のようなネストブロックは、**同名のブロックが .tf・実環境ともに 1 つだけ** の場合に中へ降りて、
内部の属性を同じルールで書き換えます（多段可。レポートの Attribute は `root_block_device.volume_size` 形式）。
ブロック内の computed 値（`after_unknown`）は無視し、sensitive な値は属性単位でスキップします。

### モジュール内のリソース

`terraform init` が生成する `.terraform/modules/modules.json`（`TF_DATA_DIR` を考慮）からモジュールのソースディレクトリを解決します。
対象はローカルパス（`./`・`../`）のモジュールのみで、`-dir` の外にあっても **`-dir` と同じ git リポジトリ内** なら書き換えます
（submodule は別リポジトリ扱い。`-dir` が git 管理外の場合は `-dir` 配下のみ）。

- **モジュール内のリテラル**: モジュールのコードを直接書き換える。
- **`attr = var.x`**: 呼び出し元 `module` ブロックの引数 `x = <リテラル>` を書き換える（1 段のみ）。
  引数が未指定（variable の `default` が効いている）場合は、その呼び出しにだけ引数を追加する（レポートに `argument added` と表示）。
  `default` 自体は他の呼び出し元にも影響するため書き換えない。

モジュールのコードや `module` ブロックは複数インスタンス（`count`/`for_each`、同じ source を指す別の module ブロック）で共有され得るため、
書き換えの影響を受ける **全インスタンスの実値（`before`）が書き込む値と一致する場合のみ** 修正します。
`var.x` の場合は、モジュール内の `var.x` の利用箇所がすべて「`count`/`for_each` なしの resource の属性（トップレベル、または単一のネストブロック内）に `var.x` そのまま」であることも条件です。

`modules.json` がない場合、モジュール内のリソースはスキップし、レポート先頭に Warning を出します。

### null

.tf 側が `x = null` の場合は実環境値で上書きします。実環境値が null の場合はスキップします（`actual_null`）。

### スキップ理由

スキップした Drift には理由コードが付き、レポート末尾の「Skipped by reason」にコード別の件数が出ます。
下表は `internal/reason` から生成しています（`go test -run TestReadmeReasonCodes -update .` で更新）。

<!-- reason-codes:start -->
| コード | 内容 |
|---|---|
| `count_for_each` | リソース自体に `count`/`for_each` がある |
| `block_not_found` | 該当する `resource`/`module`/`variable` ブロックが見つからない |
| `block_duplicated` | 同じブロックが複数ファイルで定義されている（override 等） |
| `module_manifest_missing` | `.terraform/modules/modules.json` がない（`terraform init` 未実行） |
| `module_not_in_manifest` | モジュールが modules.json に載っていない |
| `module_manifest_stale` | modules.json の `Dir` が呼び出し元の `source` と一致しない |
| `module_non_local` | registry / git 等のモジュール（およびその内部） |
| `sensitive` | sensitive な値（値はレポートにも出さない） |
| `attribute_not_defined` | 属性が .tf に書かれていない（デフォルト値からの Drift） |
| `actual_null` | 実環境値が null（import 直後など provider が読み戻さない属性のことが多く、属性削除は危険なため非対応） |
| `actual_complex` | 実環境値がネストした構造 |
| `expression` | リテラルでない式（`var.*`・`local.*`・参照・関数・補間・条件式など） |
| `collection_not_literal` | リスト/マップの中に式やネストした値がある |
| `shape_mismatch` | .tf のリテラルと実環境値の形が違う（スカラーとリスト等） |
| `value_conversion` | 実環境値を HCL の値に変換できない |
| `nested_block` | ネストブロックを属性として書き換えようとした（内部エラー相当） |
| `nested_multiple_blocks` | 同名のネストブロックが複数ある（provider schema なしでは list/set の順序を対応づけられない） |
| `nested_dynamic_block` | ネストブロックが `dynamic` で生成されている |
| `nested_block_added` | 実環境でネストブロックが追加された（ブロックの追加は非対応） |
| `nested_block_removed` | 実環境でネストブロックが削除された（ブロックの削除は非対応） |
| `nested_not_block_shaped` | plan の値がネストブロックの形をしていない |
| `plan_incomplete` | plan が不完全（`-target` 等）で、コードを共有する全インスタンスを確認できない |
| `shared_mismatch` | コードを共有する他インスタンスの実環境値が異なる |
| `shared_instance_unusable` | コードを共有する他インスタンスが作成・置換予定、または値が unknown / sensitive |
| `shared_no_instance` | 書き換えの影響を受けるインスタンスが plan に見つからない |
| `var_used_elsewhere` | `var.x` が plan で検証できない箇所（`locals`・`output`・`lifecycle`・複数ある同名ブロック・補間など）でも使われている |
| `var_type_mismatch` | 追加しようとした module 引数の値が variable の `type` に合わない |
| `module_argument_not_literal` | 呼び出し元の module 引数がリテラルでない（多段の追跡はしない） |
| `conflicting_fixes` | 同じ箇所に異なる値の修正が必要になった |
| `symlink` | 書き込み先の .tf がシンボリックリンク |
| `outside_repository` | 書き込み先が `-dir` と同じ git リポジトリの外（git 管理外なら `-dir` の外） |
| `path_unresolvable` | 書き込み先のパスを解決できない |
<!-- reason-codes:end -->

## テスト

```sh
go test ./...
go test -run TestCases -update .   # testdata/cases の期待値（want/）を現在の結果で再生成
```

E2E ケースは `testdata/cases/<group>/<name>.txtar` に 1 ファイル 1 ケースで置きます。
入力の `.tf`・`.terraform/modules/modules.json`・`plan.json` と、期待するレポート（`want/report.md`）・書き換え後のファイル（`want/<path>`）をまとめて記述します。
形式の詳細は `cases_test.go` を参照。`.git` や symlink が必要なケースのみ `boundary_test.go` に Go で書いています。

## 構成

```
main.go                     CLI・終了コード・dry-run diff 出力
internal/plan/              Plan JSON 解析・Drift 抽出（json.Number で精度保持）・モジュールアドレス正規化
internal/modules/           .terraform/modules/modules.json の読み込み
internal/reason/            スキップ理由コード（README の理由コード表の生成元）
internal/ctyconv/           interface{} → cty.Value 変換、形状判定、数値考慮の等価比較
internal/rewriter/          .tf 探索・リテラル判定（hclsyntax で再パース）・モジュール解決/共有チェック・hclwrite 書き換え・原子的保存
internal/report/            Markdown サマリー
internal/diff/              dry-run 用 unified diff
examples/                   sample.tf / sample_plan.json
```
