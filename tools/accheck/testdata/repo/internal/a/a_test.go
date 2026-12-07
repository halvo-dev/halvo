package a

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	// AC: SPEC-0101 AC-08
	os.Exit(m.Run())
}

func TestCovered(t *testing.T) {
	// AC: SPEC-0101 AC-01
	t.Log(Value())
}

// TestAbove proves its AC from the doc comment.
// AC: SPEC-0101 AC-02
func TestAbove(t *testing.T) {}

// AC: SPEC-0101 AC-03

func TestBlankLine(t *testing.T) {}

func TestSkipped(t *testing.T) {
	// AC: SPEC-0101 AC-04
	t.Skip("not here")
}

func TestFailed(t *testing.T) {
	// AC: SPEC-0101 AC-05
}

func TestWrongClass(t *testing.T) {
	// AC: SPEC-0101 AC-07
}

func helper() {
	// AC: SPEC-0101 AC-08
}

// SPEC-0101 AC-10 is mentioned informally here, and AC-10 too.
func TestInformal(t *testing.T) { helper() }

func TestRootThing(t *testing.T) {
	// AC: SPEC-0101 AC-11
}

func TestContract(t *testing.T) {
	// AC: SPEC-0101 AC-12
	// AC: SPEC-0101 AC-27
}

// AC: SPEC-0101 AC-19
func TestPerfSmoke(t *testing.T) {}

func TestReproBuild(t *testing.T) {
	// AC: SPEC-0101 AC-20
}

func TestFourCPUs(t *testing.T) {
	// AC: SPEC-0101 AC-23
}

func TestDBHost(t *testing.T) {
	// AC: SPEC-0101 AC-24
}

func TestSystemd(t *testing.T) {
	// AC: SPEC-0101 AC-25
}

func TestSuffix(t *testing.T) {
	t.Run("sub", func(t *testing.T) {
		// AC: SPEC-0101 AC-30a
	})
}
