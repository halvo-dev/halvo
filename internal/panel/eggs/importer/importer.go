// Package importer translates community eggs into Halvo egg definitions
// (SPEC-0002 § Behavior 3, § Startup tokenization, § Import translation,
// § Rule translation, § Regex translation; S-07, T-L04, security-critical).
//
// Sources are untrusted. Parsing is bounded in size, depth, node count and
// time (§ Limits); YAML anchors, aliases, merge keys, explicit tags and
// duplicate keys are rejected outright (D8). Nothing in a source is ever
// evaluated: templates are rewritten textually from fixed tables and checked
// against the generated grammar, never rendered; there is no second pass.
//
// The result is a definition plus an issue report. A source that fails
// parsing is a *SourceError (egg_source_invalid); everything else becomes
// issues.
package importer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/shared/units"
)

// Source formats (D7) and encodings.
const (
	FormatPTDLv1 = "PTDL_v1"
	FormatPTDLv2 = "PTDL_v2"
	FormatPLCNv1 = "PLCN_v1"
	FormatPLCNv2 = "PLCN_v2"
	FormatPLCNv3 = "PLCN_v3"
	FormatHalvo  = format.FormatV1
	// FormatEnvelope marks the native export file (ADR-0048 §1): the
	// definition with its uuid, update_url and icon. It imports as its
	// definition, so the result's format is FormatHalvo.
	FormatEnvelope = "halvo.egg-export/v1"

	EncodingJSON = "json"
	EncodingYAML = "yaml"
)

// Severities.
const (
	SeverityError   = "error"
	SeverityWarning = "warning"
	SeverityInfo    = "info"
)

// Issue codes (EggImportIssueCode).
const (
	CodeLimitExceeded           = "limit_exceeded"
	CodeFieldMissing            = "field_missing"
	CodeFieldInvalid            = "field_invalid"
	CodeFieldIgnored            = "field_ignored"
	CodeDuplicate               = "duplicate"
	CodeImageInvalid            = "image_invalid"
	CodePathInvalid             = "path_invalid"
	CodePlaceholderRewritten    = "placeholder_rewritten"
	CodePlaceholderUnknown      = "placeholder_unknown"
	CodeStartupShellConstruct   = "startup_shell_construct"
	CodeStartupShellInterpreter = "startup_shell_interpreter"
	CodeStopUnsupported         = "stop_unsupported"
	CodeParserUnsupported       = "parser_unsupported"
	CodeEditUnsupported         = "edit_unsupported"
	CodeRuleUntranslatable      = "rule_untranslatable"
	CodeRuleConflict            = "rule_conflict"
	CodeDefaultInvalid          = "default_invalid"
	CodeVariableRenamed         = "variable_renamed"
	CodeVariableAccessAdjusted  = "variable_access_adjusted"
	CodeInheritanceDropped      = "inheritance_dropped"
	CodeInheritanceUnresolved   = "inheritance_unresolved"
	CodeScriptNormalized        = "script_normalized"
	CodeScriptReferencesRenamed = "script_references_renamed"
	CodeFeatureUnknown          = "feature_unknown"
	// CodeRuntimeSuggested (SPEC-0004 D26).
	CodeRuntimeSuggested = "runtime_suggested"
)

// Bounds of an issue (EggImportIssue).
const (
	MaxDetailBytes       = 512
	MaxDetailSourceBytes = 128
	MaxPointerBytes      = 1024
)

// Issue is one entry of the issue report.
type Issue struct {
	Severity      string
	Code          string
	SourcePointer *string
	TargetPointer *string
	Detail        string
}

// Result is the outcome of one import.
type Result struct {
	Format     string
	Encoding   string
	SHA256     string
	SourceUUID *string
	UpdateURL  *string
	// Definition is nil if no structurally complete definition could be
	// produced (only a halvo.egg/v1 source that does not decode).
	Definition   *format.Definition
	Issues       []Issue
	Truncated    bool
	ErrorCount   int
	WarningCount int
}

// Options configure one import; the zero value uses the wall clock.
type Options struct {
	// Now returns the current time; the 2 s deadline starts at the first
	// call (tests inject a clock that jumps past it).
	Now func() time.Time
	// Parent is the definition of a stored egg, from which a source with
	// config_from, config.extends or copy_script_from gets the parts it
	// inherits (D48). It is only read. Stored eggs are complete, so a parent
	// has no parent of its own here.
	Parent *format.Definition
}

// maxYAMLParses bounds the YAML parses at a time in the process: the parser
// builds its whole tree before the node limit applies, up to 245 MiB for a
// hostile source of MaxSourceBytes (S-07).
const maxYAMLParses = 2

var yamlSlots = make(chan struct{}, maxYAMLParses)

// inYAMLSlot runs parse in one of the slots; it waits for one until ctx ends.
func inYAMLSlot(ctx context.Context, parse func() error) error {
	select {
	case yamlSlots <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-yamlSlots }()
	return parse()
}

// Import is ImportContext without a context, for tools.
func Import(data []byte, opt Options) (Result, error) {
	return ImportContext(context.Background(), data, opt)
}

// ImportContext parses and translates one source. A *SourceError means
// egg_source_invalid; the result is then empty. A YAML source may wait for
// other parses until ctx ends; its deadline starts after the wait.
func ImportContext(ctx context.Context, data []byte, opt Options) (Result, error) {
	now := opt.Now
	if now == nil {
		now = time.Now
	}
	var b *budget
	start := func() { b = &budget{now: now, deadline: now().Add(Deadline)} }
	if len(data) > MaxSourceBytes {
		return Result{}, invalid("The source is larger than " + units.Bound(MaxSourceBytes) + ".")
	}
	if len(data) == 0 {
		return Result{}, invalid("The source is empty.")
	}
	sum := sha256.Sum256(data)
	res := Result{SHA256: hex.EncodeToString(sum[:])}
	var root *Node
	var err error
	if first := firstNonSpace(data); first == '{' {
		res.Encoding = EncodingJSON
		start()
		root, err = parseJSON(data, 1, b)
	} else {
		res.Encoding = EncodingYAML
		err = inYAMLSlot(ctx, func() (err error) {
			start()
			root, err = parseYAML(data, b)
			return err
		})
	}
	if err != nil {
		return Result{}, err
	}
	if root.Kind != Object {
		return Result{}, invalid("The source is not an object.")
	}
	t := &translator{b: b, root: root, parent: opt.Parent}
	marker, _ := root.Get("format").Str()
	switch {
	case marker == FormatHalvo && !root.Has("meta"):
		if res.Encoding != EncodingJSON {
			return Result{}, invalid("halvo.egg/v1 sources must be JSON.")
		}
		res.Format, t.format = FormatHalvo, FormatHalvo
		res.Definition = t.native(root, "")
	case marker == FormatEnvelope && !root.Has("meta"):
		res.Format, t.format = FormatHalvo, FormatHalvo
		if res.Definition, err = t.envelope(); err != nil {
			return Result{}, err
		}
		res.SourceUUID, res.UpdateURL = t.sourceUUID, t.updateURL
	default:
		version, _ := root.Get("meta").Get("version").Str()
		switch version {
		case FormatPTDLv1, FormatPTDLv2, FormatPLCNv1, FormatPLCNv2, FormatPLCNv3:
		default:
			return Result{}, invalid("The source has no supported format marker (PTDL_v1, PTDL_v2, PLCN_v1, PLCN_v2, PLCN_v3, halvo.egg/v1 or halvo.egg-export/v1).")
		}
		res.Format = version
		t.format = version
		def, err := t.translate()
		if err != nil {
			return Result{}, err
		}
		res.Definition = &def
		res.SourceUUID, res.UpdateURL = t.sourceUUID, t.updateURL
	}
	if err := b.tick(); err != nil {
		return Result{}, err
	}
	if !now().Before(b.deadline) {
		return Result{}, errDeadline
	}
	if t.parent != nil && !t.inheritsConfig() && !t.inheritsScript() {
		t.infof(CodeFieldIgnored, "", "", "The source inherits nothing; the parent egg was not used.")
	}
	if res.Definition != nil {
		t.validate(*res.Definition)
	}
	res.Issues, res.Truncated, res.ErrorCount, res.WarningCount = finish(t.issues)
	return res, nil
}

func firstNonSpace(data []byte) byte {
	for _, c := range data {
		switch c {
		case ' ', '\t', '\r', '\n':
			continue
		}
		return c
	}
	return 0
}

// finish orders the issues by severity (stable), counts them and keeps at
// most MaxIssues.
func finish(all []Issue) ([]Issue, bool, int, int) {
	rank := map[string]int{SeverityError: 0, SeverityWarning: 1, SeverityInfo: 2}
	slices.SortStableFunc(all, func(a, b Issue) int { return rank[a.Severity] - rank[b.Severity] })
	errs, warns := 0, 0
	for _, i := range all {
		switch i.Severity {
		case SeverityError:
			errs++
		case SeverityWarning:
			warns++
		}
	}
	truncated := len(all) > MaxIssues
	if truncated {
		all = all[:MaxIssues]
	}
	if all == nil {
		all = []Issue{}
	}
	return all, truncated, errs, warns
}

// pointer appends one RFC 6901 reference token.
func pointer(base string, token string) string {
	token = strings.ReplaceAll(token, "~", "~0")
	token = strings.ReplaceAll(token, "/", "~1")
	return base + "/" + token
}

func pointerIdx(base string, i int) string { return base + "/" + strconv.Itoa(i) }

// truncateBytes cuts s to at most n bytes at a UTF-8 boundary.
func truncateBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

// truncateChars cuts s to at most n characters.
func truncateChars(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i, c := 0, 0
	for i < len(s) && c < n {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
		c++
	}
	return s[:i]
}

// quote renders at most 128 bytes of source text for an issue detail.
func quote(s string) string {
	short := truncateBytes(s, MaxDetailSourceBytes)
	q := strconv.Quote(short)
	if short != s {
		q += "…"
	}
	return q
}
