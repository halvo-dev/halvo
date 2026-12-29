// Package export writes an egg definition as a file for Halvo
// (halvo.egg-export/v1), Pterodactyl (PTDL_v2) or Pelican (PLCN_v3) and
// reports what the chosen format cannot carry (ADR-0048 §1, SPEC-0013 D36).
//
// It is the inverse of the importer: placeholders, rules, stop signals and
// config files go back to the upstream forms the importer reads, and every
// rule and startup line is checked against the importer's own functions.
// Importing a file gives the exported definition except for exactly the
// fields of the report. Nothing is left out without a report entry.
//
// The input holds egg-level data only: no server value, row ID, panel URL or
// node data can reach a file (S-13).
package export

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// Formats and encodings (EggExportFormat, EggExportEncoding).
const (
	FormatHalvo  = "halvo"
	FormatPTDLv2 = "ptdl_v2"
	FormatPLCNv3 = "plcn_v3"

	EncodingJSON = "json"
	EncodingYAML = "yaml"
)

// Report codes (EggExportReportCode).
const (
	CodeStartupExtraDropped  = "startup_extra_dropped"
	CodeRuleUnrepresentable  = "rule_unrepresentable"
	CodeParserUnsupported    = "parser_unsupported"
	CodeStopUnrepresentable  = "stop_unrepresentable"
	CodeStartedRegexDropped  = "started_regex_dropped" // of the contract; every pattern has an upstream form now
	CodeFieldUnsupported     = "field_unsupported"
	CodeHiddenDefaultBlanked = "hidden_default_blanked"
	CodeUpdateURLHasQuery    = "update_url_has_query"
)

// updateURLPointer names the update URL, which the definition does not
// hold, by its place in the EggRecord.
const updateURLPointer = "/source/update_url"

// iconPointer names the icon, which is not in the definition either, by its
// place in the halvo export file.
const iconPointer = "/icon"

// Bounds of the contract's export schemas.
const (
	// MaxBytes bounds a file (S-07). It is the importer's source bound, so
	// every file imports back.
	MaxBytes            = importer.MaxSourceBytes
	MaxLossy            = 256
	maxStartupLineChars = 16384
	maxPlcnStopChars    = 255
	// maxPtdlChars is Pterodactyl's bound of the author and stop columns.
	maxPtdlChars = 191
	maxSlug      = 64
)

// ErrTooLarge is a file over MaxBytes. The bounds of a definition and of an
// icon keep every file below it.
var ErrTooLarge = errors.New("export: the file is larger than the export bound")

// Input is everything a file is made from.
type Input struct {
	Definition format.Definition
	// UUID is the imported source UUID or the egg's own export UUID.
	UUID      string
	UpdateURL *string
	// UpdateURLDropped: the egg has an update URL that no file may hold.
	UpdateURLDropped bool
	// Icon is a PNG data URI, or nil.
	Icon       *string
	ExportedAt time.Time
}

// Options select the format.
type Options struct {
	Format                string
	IncludeHiddenDefaults bool
}

// Lossy is one field the file leaves out, or an update URL to check.
type Lossy struct {
	Pointer string
	Code    string
}

// Report is what a file leaves out.
type Report struct {
	Lossy []Lossy
	// HiddenDefaults are the env names of the blanked hidden defaults.
	HiddenDefaults []string
}

// ReportOf returns the report of the file File renders from in.
func ReportOf(in Input, opt Options) Report {
	_, r := build(in, opt)
	return r
}

// File renders the export file.
func File(in Input, opt Options, encoding string) ([]byte, error) {
	doc, _ := build(in, opt)
	compact, err := marshal(doc)
	if err != nil {
		return nil, err
	}
	var out []byte
	if encoding == EncodingYAML {
		out, err = toYAML(compact)
	} else {
		var buf bytes.Buffer
		err = json.Indent(&buf, compact, "", "    ")
		buf.WriteByte('\n')
		out = buf.Bytes()
	}
	if err != nil {
		return nil, err
	}
	if len(out) > MaxBytes {
		out = compact // JSON is YAML too; only the layout is lost
	}
	if len(out) > MaxBytes {
		return nil, ErrTooLarge
	}
	return out, nil
}

// Filename is egg-<slug>.<encoding>; the slug has only [a-z0-9-] (S-12).
func Filename(name, encoding string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	slug := b.String()
	slug = strings.Trim(slug[:min(len(slug), maxSlug)], "-")
	if slug == "" {
		slug = "export"
	}
	return "egg-" + slug + "." + encoding
}

type exporter struct {
	opt    Options
	report Report
}

func (x *exporter) lose(code, pointer string) {
	x.report.Lossy = append(x.report.Lossy, Lossy{Pointer: pointer, Code: code})
}

func at(base string, i int) string { return base + "/" + strconv.Itoa(i) }

// build maps the definition field by field in definition order, so the
// report is in that order too.
func build(in Input, opt Options) (any, Report) {
	x := &exporter{opt: opt, report: Report{Lossy: []Lossy{}, HiddenDefaults: []string{}}}
	var doc any
	if opt.Format == FormatHalvo {
		doc = x.native(in)
	} else {
		doc = x.foreign(in)
	}
	x.report.Lossy = bounded(x.report.Lossy)
	return doc, x.report
}

// bounded keeps the report within MaxLossy: entries of a very lossy
// definition are first merged into their list element (/variables/3).
func bounded(list []Lossy) []Lossy {
	if len(list) <= MaxLossy {
		return list
	}
	out := []Lossy{}
	for _, l := range list {
		if p := strings.SplitN(l.Pointer, "/", 4); len(p) == 4 {
			l.Pointer = strings.Join(p[:3], "/")
		}
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out[:min(len(out), MaxLossy)]
}

// defaultOf returns the exported default of variable i: a hidden one is
// blank unless the admin asked for it.
func (x *exporter) defaultOf(i int, v format.Variable) string {
	if v.UserAccess != "hidden" || v.Default == "" || x.opt.IncludeHiddenDefaults {
		return v.Default
	}
	x.lose(CodeHiddenDefaultBlanked, at("/variables", i)+"/default")
	x.report.HiddenDefaults = append(x.report.HiddenDefaults, v.EnvName)
	return ""
}

// updateURL returns the update URL of the file. An entry never holds any
// part of the URL. It comes first, so a long report keeps it.
func (x *exporter) updateURL(in Input) *string {
	if in.UpdateURLDropped {
		x.lose(CodeFieldUnsupported, updateURLPointer)
		return nil
	}
	if in.UpdateURL != nil {
		// Parameters or a fragment can carry an access token.
		if u, err := url.Parse(*in.UpdateURL); err != nil || u.RawQuery != "" || u.Fragment != "" {
			x.lose(CodeUpdateURLHasQuery, updateURLPointer)
		}
	}
	return in.UpdateURL
}

type nativeFile struct {
	Format     string            `json:"format"`
	ExportedAt string            `json:"exported_at"`
	UUID       string            `json:"uuid"`
	UpdateURL  *string           `json:"update_url"`
	Icon       *string           `json:"icon"`
	Definition format.Definition `json:"definition"`
}

func timestamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (x *exporter) native(in Input) nativeFile {
	updateURL := x.updateURL(in)
	def := in.Definition.Clone()
	for i := range def.Variables {
		def.Variables[i].Default = x.defaultOf(i, def.Variables[i])
	}
	return nativeFile{Format: importer.FormatEnvelope, ExportedAt: timestamp(in.ExportedAt), UUID: in.UUID,
		UpdateURL: updateURL, Icon: in.Icon, Definition: def}
}
