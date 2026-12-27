package main

import (
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
)

// task0526ErrorStatuses is the native code of SPEC-0016 D30: a job behind a
// compat route still runs after 30 seconds.
var task0526ErrorStatuses = map[apierrors.Code]int{"operation_pending": 504}

// Task: TASK-0526
func TestGeneratedErrorCatalogTask0526(t *testing.T) {
	for code, status := range task0526ErrorStatuses {
		if d, ok := apierrors.Describe(code); !ok || d.Status != status || d.Type != "urn:halvo:problem:"+string(code) || d.Title == "" {
			t.Errorf("error %s: %+v", code, d)
		}
	}
}
