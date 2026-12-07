package backup

import (
	"strings"
	"testing"
)

// GA-02 (TASK-0231): the description shares strictjson's verdicts; a lone
// surrogate escape is refused instead of decoding to U+FFFD.
func TestDescriptionLoneSurrogate(t *testing.T) {
	ok := string(description())
	if _, err := Description([]byte(ok)); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{
		strings.Replace(ok, `"name":"Test"`, `"name":"Te\ud800st"`, 1),
		strings.Replace(ok, `"name":"Test"`, `"name":"Test","\u006eame":"again"`, 1),
	} {
		if _, err := Description([]byte(b)); err == nil {
			t.Errorf("accepted %s", b)
		}
	}
}
