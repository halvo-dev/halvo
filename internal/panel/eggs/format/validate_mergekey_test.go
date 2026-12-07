package format

import "testing"

// The daemon refuses a YAML edit key with a "<<" segment because it would
// write a merge key; the panel validator applies the same rule so an egg is
// rejected at import instead of failing at server start.
func TestValidEditKeyRejectsYAMLMergeSegment(t *testing.T) {
	for _, key := range []string{"<<", "a.<<", "<<.b"} {
		if ValidEditKey("yaml", key) {
			t.Errorf("ValidEditKey(yaml, %q) = true, want false", key)
		}
	}
	if !ValidEditKey("json", "<<") {
		t.Error(`ValidEditKey(json, "<<") = false; "<<" is an ordinary JSON key`)
	}
	if !ValidEditKey("yaml", `a\.<<`) {
		t.Error(`ValidEditKey(yaml, "a\\.<<") = false; the segment is "a.<<", not "<<"`)
	}
}
