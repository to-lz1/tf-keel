// Package reason defines why tf-keel skips a drift. Each skip carries a
// stable Code, for aggregation and tests, and a human-readable Detail.
package reason

import "fmt"

type Code string

// Reason explains why a drift was skipped. Functions return *Reason, nil
// meaning "no reason to skip".
type Reason struct {
	Code   Code
	Detail string
}

func New(code Code, format string, args ...interface{}) *Reason {
	return &Reason{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Wrap prefixes the detail of r, keeping its code.
func Wrap(r *Reason, format string, args ...interface{}) *Reason {
	return &Reason{Code: r.Code, Detail: fmt.Sprintf(format, args...) + r.Detail}
}

func (r *Reason) String() string { return r.Detail }

// Codes, grouped as in the report. Keep All in sync: it documents each
// code in README.md.
const (
	// Locating the code.
	CountForEach          Code = "count_for_each"
	BlockNotFound         Code = "block_not_found"
	BlockDuplicated       Code = "block_duplicated"
	ModuleManifestMissing Code = "module_manifest_missing"
	ModuleNotInManifest   Code = "module_not_in_manifest"
	ModuleManifestStale   Code = "module_manifest_stale"
	ModuleNonLocal        Code = "module_non_local"

	// The attribute and its values.
	Sensitive           Code = "sensitive"
	AttributeNotDefined Code = "attribute_not_defined"
	ActualNull          Code = "actual_null"
	ActualComplex       Code = "actual_complex"
	Expression          Code = "expression"
	CollectionNotLit    Code = "collection_not_literal"
	ShapeMismatch       Code = "shape_mismatch"
	ValueConversion     Code = "value_conversion"

	// Nested blocks.
	NestedBlock         Code = "nested_block"
	NestedMultiple      Code = "nested_multiple_blocks"
	NestedDynamic       Code = "nested_dynamic_block"
	NestedBlockAdded    Code = "nested_block_added"
	NestedBlockRemoved  Code = "nested_block_removed"
	NestedNotBlockShape Code = "nested_not_block_shaped"

	// Module code shared by several instances, and var.x.
	PlanIncomplete     Code = "plan_incomplete"
	SharedMismatch     Code = "shared_mismatch"
	SharedUnusable     Code = "shared_instance_unusable"
	SharedNoInstance   Code = "shared_no_instance"
	VarUsedElsewhere   Code = "var_used_elsewhere"
	VarTypeMismatch    Code = "var_type_mismatch"
	ModuleArgNotLit    Code = "module_argument_not_literal"
	ConflictingChanges Code = "conflicting_fixes"

	// Where tf-keel may write.
	Symlink           Code = "symlink"
	OutsideRepository Code = "outside_repository"
	PathUnresolvable  Code = "path_unresolvable"
)

// Info documents a code.
type Info struct {
	Code    Code
	Summary string
}

// All lists every code with its description, in report order.
var All = []Info{
	{CountForEach, "リソース自体に `count`/`for_each` がある"},
	{BlockNotFound, "該当する `resource`/`module`/`variable` ブロックが見つからない"},
	{BlockDuplicated, "同じブロックが複数ファイルで定義されている（override 等）"},
	{ModuleManifestMissing, "`.terraform/modules/modules.json` がない（`terraform init` 未実行）"},
	{ModuleNotInManifest, "モジュールが modules.json に載っていない"},
	{ModuleManifestStale, "modules.json の `Dir` が呼び出し元の `source` と一致しない"},
	{ModuleNonLocal, "registry / git 等のモジュール（およびその内部）"},

	{Sensitive, "sensitive な値（値はレポートにも出さない）"},
	{AttributeNotDefined, "属性が .tf に書かれていない（デフォルト値からの Drift）"},
	{ActualNull, "実環境値が null（import 直後など provider が読み戻さない属性のことが多く、属性削除は危険なため非対応）"},
	{ActualComplex, "実環境値がネストした構造"},
	{Expression, "リテラルでない式（`var.*`・`local.*`・参照・関数・補間・条件式など）"},
	{CollectionNotLit, "リスト/マップの中に式やネストした値がある"},
	{ShapeMismatch, ".tf のリテラルと実環境値の形が違う（スカラーとリスト等）"},
	{ValueConversion, "実環境値を HCL の値に変換できない"},

	{NestedBlock, "ネストブロックを属性として書き換えようとした（内部エラー相当）"},
	{NestedMultiple, "同名のネストブロックが複数ある（provider schema なしでは list/set の順序を対応づけられない）"},
	{NestedDynamic, "ネストブロックが `dynamic` で生成されている"},
	{NestedBlockAdded, "実環境でネストブロックが追加された（ブロックの追加は非対応）"},
	{NestedBlockRemoved, "実環境でネストブロックが削除された（ブロックの削除は非対応）"},
	{NestedNotBlockShape, "plan の値がネストブロックの形をしていない"},

	{PlanIncomplete, "plan が不完全（`-target` 等）で、コードを共有する全インスタンスを確認できない"},
	{SharedMismatch, "コードを共有する他インスタンスの実環境値が異なる"},
	{SharedUnusable, "コードを共有する他インスタンスが作成・置換予定、または値が unknown / sensitive"},
	{SharedNoInstance, "書き換えの影響を受けるインスタンスが plan に見つからない"},
	{VarUsedElsewhere, "`var.x` が plan で検証できない箇所（`locals`・`output`・`lifecycle`・複数ある同名ブロック・補間など）でも使われている"},
	{VarTypeMismatch, "追加しようとした module 引数の値が variable の `type` に合わない"},
	{ModuleArgNotLit, "呼び出し元の module 引数がリテラルでない（多段の追跡はしない）"},
	{ConflictingChanges, "同じ箇所に異なる値の修正が必要になった"},

	{Symlink, "書き込み先の .tf がシンボリックリンク"},
	{OutsideRepository, "書き込み先が `-dir` と同じ git リポジトリの外（git 管理外なら `-dir` の外）"},
	{PathUnresolvable, "書き込み先のパスを解決できない"},
}
