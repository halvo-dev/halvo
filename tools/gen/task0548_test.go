package main

import (
	"testing"
)

// The uploaded picture in the export of an account: an optional field of a
// closed schema, so an export without one looks as before. Its bound is the
// largest picture the panel stores, 1 MiB, in base64.
//
// Task: TASK-0548 AC-02
func TestTASK0548ExportAvatar(t *testing.T) {
	schemas := componentSchemas(t, "contracts/openapi/panel.yaml")
	requireTask0511Optional(t, schemas, map[string][]string{"AccountExport": {"avatar"}})
	export := lookup(schemas, "AccountExport")
	requireTask0509Value(t, export, "additionalProperties", "false")
	requireTask0509Value(t, lookup(lookup(export, "properties"), "avatar"), "$ref", componentPrefix+"AccountExportAvatar")
	closedObject(t, schemas, "AccountExportAvatar", "content_type width height updated_at data", "content_type width height updated_at data")
	properties := lookup(lookup(schemas, "AccountExportAvatar"), "properties")
	if types := names(lookup(lookup(properties, "content_type"), "enum")); len(types) != 1 || types[0] != "image/png" {
		t.Errorf("content types %v, want image/png alone", types)
	}
	for _, side := range []string{"width", "height"} {
		requireTask0509Value(t, lookup(properties, side), "minimum", "1")
		requireTask0509Value(t, lookup(properties, side), "maximum", "512")
	}
	data := lookup(properties, "data")
	requireTask0509Value(t, data, "contentEncoding", "base64")
	requireTask0509Value(t, data, "contentMediaType", "image/png")
	requireTask0509Value(t, data, "maxLength", "1398104")
}
