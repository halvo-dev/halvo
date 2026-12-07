package units

import (
	"math"
	"testing"
)

func TestFormatBytes(t *testing.T) {
	cases := []struct {
		n      int64
		s      System
		locale string
		want   string
	}{
		{0, Binary, "en", "0 B"},
		{1023, Binary, "en", "1,023 B"},
		{1023, Binary, "de", "1.023 B"},
		{1024, Binary, "en", "1 KiB"},
		{1536, Binary, "en", "1.5 KiB"},
		{1536, Binary, "de", "1,5 KiB"},
		{MiB, Binary, "en", "1 MiB"},
		{1048575, Binary, "en", "1 MiB"}, // 1023.999 KiB rounds into the next unit
		{5 * MiB / 2, Binary, "de-DE", "2,5 MiB"},
		{1023 * MiB, Binary, "en", "1,023 MiB"},
		{1 << 30, Binary, "en", "1 GiB"},
		{1 << 40, Binary, "en", "1 TiB"},
		{999, Decimal, "en", "999 B"},
		{1000, Decimal, "en", "1 kB"},
		{1500, Decimal, "de", "1,5 kB"},
		{MiB, Decimal, "en", "1 MB"},
		{2_500_000_000, Decimal, "en", "2.5 GB"},
		{1_000_000_000_000, Decimal, "en", "1 TB"},
		{math.MaxInt64, Binary, "en", "8 EiB"},
		{math.MaxInt64, Decimal, "en", "9.2 EB"},
		{-5, Binary, "en", "-5 B"},
		{-5000, Binary, "de", "-5.000 B"},
	}
	for _, c := range cases {
		if got := FormatBytes(c.n, c.s, c.locale); got != c.want {
			t.Errorf("FormatBytes(%d, %s, %s) = %q, want %q", c.n, c.s, c.locale, got, c.want)
		}
	}
}

func TestFormatBytesUnknownSystemIsBinary(t *testing.T) {
	if got := FormatBytes(2048, System("bogus"), "en"); got != "2 KiB" {
		t.Fatalf("got %q", got)
	}
}

func TestFormatMiB(t *testing.T) {
	if got := FormatMiB(2048, Binary, "en"); got != "2 GiB" {
		t.Fatalf("binary: %q", got)
	}
	if got := FormatMiB(2048, Decimal, "de"); got != "2,1 GB" {
		t.Fatalf("decimal: %q", got)
	}
	if got := FormatMiB(math.MaxInt64, Binary, "en"); got != "8 EiB" {
		t.Fatalf("overflow: %q", got)
	}
}

func TestResolve(t *testing.T) {
	cases := []struct {
		user, instance string
		want           System
	}{
		{"", "", Binary},
		{"", "decimal", Decimal},
		{"binary", "decimal", Binary},
		{"decimal", "binary", Decimal},
		{"bogus", "decimal", Decimal},
		{"bogus", "bogus", Binary},
	}
	for _, c := range cases {
		if got := Resolve(c.user, c.instance); got != c.want {
			t.Errorf("Resolve(%q, %q) = %s, want %s", c.user, c.instance, got, c.want)
		}
	}
	if _, ok := Parse(""); ok {
		t.Fatal("empty parsed")
	}
}
