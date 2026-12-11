package report

import _ "embed"

// Schema is the JSON Schema (draft 2020-12) for the single-input JSON
// report (v1), printed by `k8s-doctor schema`.
//
//go:embed schema/report.v1.json
var Schema []byte

// SchemaV2 is the JSON Schema for the multi-target report (v2), printed by
// `k8s-doctor schema v2`.
//
//go:embed schema/report.v2.json
var SchemaV2 []byte
