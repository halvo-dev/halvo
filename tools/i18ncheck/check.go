package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Config names the sources of one check run; paths are relative to Root.
type Config struct {
	Root string
	// Locales are the shipped locales; the first is the source locale
	// whose catalog text is the message ID (lingui).
	Locales []string
	// Community are the locales that hold only what is translated so far;
	// `pnpm i18n:check` verifies their catalogs, this tool the rest.
	Community []string
	// Catalogs is the lingui PO catalog of each locale.
	Catalogs map[string]string
	// Errors and Permissions are the contract catalogs; OpenAPI holds the
	// NotificationKind and SystemBannerKind enums.
	Errors, Permissions, OpenAPI string
	// ErrorMessages, NotificationMessages and BannerMessages are the keyed
	// TypeScript catalogs (`code: msg`…``) of the error codes, the
	// notification kinds and the system banner kinds.
	ErrorMessages, NotificationMessages, BannerMessages Keyed
	// NotificationParams and BannerParams are the placeholder names each
	// kind may use (TASK-0123: NotificationParams per kind).
	NotificationParams, BannerParams map[string][]string
	// MailTemplates holds <directory of the locale>/mail.{txt,html}.tmpl;
	// MailTemplateNames are the templates every locale must define.
	MailTemplates     string
	MailTemplateNames []string
	// Allowlist is the decimal unit allowlist; GoRoots and TSRoots are
	// scanned for string literals.
	Allowlist        string
	GoRoots, TSRoots []string
}

// Keyed is an object literal in a TypeScript file.
type Keyed struct{ File, Object string }

// Finding is one failed check.
type Finding struct {
	Check, File string
	Line        int
	Message     string
}

func (f Finding) String() string {
	loc := f.File
	if f.Line > 0 {
		loc = fmt.Sprintf("%s:%d", f.File, f.Line)
	}
	return fmt.Sprintf("%s: %s: %s", loc, f.Check, f.Message)
}

type run struct {
	cfg              Config
	findings         []Finding
	catalogs         map[string]*catalog
	allow            []*allowEntry
	formalExceptions map[string]bool
}

func (r *run) add(check, file string, line int, format string, args ...any) {
	r.findings = append(r.findings, Finding{Check: check, File: file, Line: line, Message: fmt.Sprintf(format, args...)})
}

func (r *run) path(rel string) string { return filepath.Join(r.cfg.Root, filepath.FromSlash(rel)) }

func (r *run) rel(p string) string {
	if rel, err := filepath.Rel(r.cfg.Root, p); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}

// Check runs every check and returns the findings in a stable order. An
// error means a source could not be read at all.
func Check(cfg Config) ([]Finding, error) {
	r := &run{cfg: cfg, catalogs: map[string]*catalog{}}
	if err := r.loadFormalExceptions(); err != nil {
		return nil, err
	}
	if len(cfg.Locales) < 2 {
		return nil, fmt.Errorf("i18ncheck: at least two locales")
	}
	for _, loc := range cfg.Locales {
		c, err := readPO(r.path(cfg.Catalogs[loc]))
		if err != nil {
			return nil, fmt.Errorf("i18ncheck: catalog %s: %w", loc, err)
		}
		r.catalogs[loc] = c
	}
	for _, loc := range cfg.Community {
		c, err := readPO(r.path(cfg.Catalogs[loc]))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("i18ncheck: catalog %s: %w", loc, err)
		}
		r.catalogs[loc] = c
	}
	allow, err := readAllowlist(r.path(cfg.Allowlist))
	if err != nil {
		return nil, fmt.Errorf("i18ncheck: allowlist: %w", err)
	}
	r.allow = allow
	codes, err := errorCodes(r.path(cfg.Errors))
	if err != nil {
		return nil, err
	}
	notif, banners, err := kinds(r.path(cfg.OpenAPI))
	if err != nil {
		return nil, err
	}
	r.checkKeyed("errors", cfg.ErrorMessages, codes, nil)
	r.checkKeyed("notifications", cfg.NotificationMessages, notif, cfg.NotificationParams)
	r.checkKeyed("banners", cfg.BannerMessages, banners, cfg.BannerParams)
	if err := r.checkPermissions(); err != nil {
		return nil, err
	}
	r.checkTemplates()
	r.informalCatalogs()
	r.checkUnits()
	for key, used := range r.formalExceptions {
		if !used {
			r.add("sie", "tools/i18ncheck/formal-exceptions.json", 0, "unused exception %q", key)
		}
	}
	slices.SortStableFunc(r.findings, func(a, b Finding) int {
		if c := strings.Compare(a.File, b.File); c != 0 {
			return c
		}
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		return strings.Compare(a.Message, b.Message)
	})
	return r.findings, nil
}

func readYAML(path string, v any) error {
	data, err := os.ReadFile(path) //nolint:gosec // a contract file of the repository
	if err != nil {
		return fmt.Errorf("i18ncheck: %w", err)
	}
	if err := yaml.Unmarshal(data, v); err != nil {
		return fmt.Errorf("i18ncheck: %s: %w", path, err)
	}
	return nil
}

func errorCodes(path string) ([]string, error) {
	var doc struct {
		Errors []struct {
			Code string `yaml:"code"`
		} `yaml:"errors"`
	}
	if err := readYAML(path, &doc); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(doc.Errors))
	for _, e := range doc.Errors {
		out = append(out, e.Code)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("i18ncheck: %s: no error codes", path)
	}
	return out, nil
}

func kinds(path string) (notifications, banners []string, err error) {
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Enum []string `yaml:"enum"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := readYAML(path, &doc); err != nil {
		return nil, nil, err
	}
	notifications = doc.Components.Schemas["NotificationKind"].Enum
	banners = doc.Components.Schemas["SystemBannerKind"].Enum
	if len(notifications) == 0 || len(banners) == 0 {
		return nil, nil, fmt.Errorf("i18ncheck: %s: NotificationKind or SystemBannerKind has no enum", path)
	}
	return notifications, banners, nil
}

// checkKeyed verifies a keyed catalog (SPEC-0013 D18): every key has an
// entry, the source text is in every locale's catalog with a non-empty
// translation and the same placeholders, placeholders stay within params
// (when given), and no key is unknown to the contract.
func (r *run) checkKeyed(check string, k Keyed, keys []string, params map[string][]string) {
	entries, err := readKeyed(r.path(k.File), k.Object)
	if err != nil {
		r.add(check, k.File, 0, "cannot read the %s catalog %s: %v", check, k.Object, err)
		return
	}
	byKey := map[string]keyedEntry{}
	for _, e := range entries {
		if _, dup := byKey[e.Key]; dup {
			r.add(check, k.File, e.Line, "%s is listed twice", e.Key)
		}
		byKey[e.Key] = e
	}
	for _, key := range keys {
		e, ok := byKey[key]
		if !ok {
			r.add(check, k.File, 0, "%s has no text in %s (a missing translation fails CI, D18)", key, k.Object)
			continue
		}
		if strings.TrimSpace(e.MsgID) == "" {
			r.add(check, k.File, e.Line, "%s has an empty text", key)
			continue
		}
		srcArgs, err := icuArgs(e.MsgID)
		if err != nil {
			r.add(check, k.File, e.Line, "%s: malformed message: %v", key, err)
			continue
		}
		if allowedArgs, ok := params[key]; params != nil {
			for _, a := range srcArgs {
				a = strings.TrimSuffix(a, " #")
				if !ok || !slices.Contains(allowedArgs, a) {
					r.add(check, k.File, e.Line, "%s uses the placeholder {%s}, which is not one of its params %v", key, a, allowedArgs)
				}
			}
		}
		for i, loc := range r.cfg.Locales {
			c := r.catalogs[loc]
			pe, ok := c.Entries[e.MsgID]
			if !ok {
				r.add(check, r.rel(c.Path), 0, "%s: %q is not in the %s catalog (run the extraction)", key, clip(e.MsgID), loc)
				continue
			}
			if i == 0 && pe.Str == "" {
				continue // the source locale may leave msgstr empty
			}
			if strings.TrimSpace(pe.Str) == "" {
				r.add(check, r.rel(c.Path), pe.Line, "%s has no %s translation", key, loc)
				continue
			}
			got, err := icuArgs(pe.Str)
			if err != nil {
				r.add(check, r.rel(c.Path), pe.Line, "%s: malformed %s translation: %v", key, loc, err)
				continue
			}
			if !slices.Equal(got, srcArgs) {
				r.add(check, r.rel(c.Path), pe.Line, "%s: the %s translation uses %v, the source %v", key, loc, got, srcArgs)
			}
		}
	}
	known := map[string]bool{}
	for _, key := range keys {
		known[key] = true
	}
	for _, e := range entries {
		if !known[e.Key] {
			r.add(check, k.File, e.Line, "%s is not a %s value of the contract", e.Key, check)
		}
	}
}

// checkPermissions verifies that every permission of permissions.yaml has
// a description in every locale (SPEC-0013 D15, D18); German ones use Sie.
func (r *run) checkPermissions() error {
	var doc struct {
		Permissions []map[string]any `yaml:"permissions"`
	}
	if err := readYAML(r.path(r.cfg.Permissions), &doc); err != nil {
		return err
	}
	if len(doc.Permissions) == 0 {
		return fmt.Errorf("i18ncheck: %s: no permissions", r.cfg.Permissions)
	}
	for _, p := range doc.Permissions {
		key, _ := p["key"].(string)
		for _, loc := range r.cfg.Locales {
			d, _ := p["description_"+loc].(string)
			if strings.TrimSpace(d) == "" {
				r.add("permissions", r.cfg.Permissions, 0, "%s has no description_%s", key, loc)
				continue
			}
			if strings.HasPrefix(loc, "de") {
				if w := r.formalWord(r.cfg.Permissions, d); w != "" {
					r.add("permissions", r.cfg.Permissions, 0, "%s: description_%s addresses the reader with %q; German copy uses Sie (SPEC-0009 D81)", key, loc, w)
				}
			}
		}
	}
	return nil
}

// informalWords are the informal second-person forms German copy must not
// use (SPEC-0009 D81, SPEC-0013 D15: formal "Sie"). This is a word list,
// not full D81 enforcement: informal imperatives ("Klicke", "Gib … ein")
// and all-caps forms are not detected and stay a review item.
// Matching is case-sensitive (lower case or capitalized), so HALVO_LOG_DIR
// is not "dir".
var informalWords = regexp.MustCompile(`(?:^|[^\p{L}])([dD]u|[dD]ich|[dD]ir|[dD]ein|[dD]eine|[dD]einen|[dD]einem|[dD]einer|[dD]eines|[eE]uch|[eE]uer|[eE]ure|[eE]uren|[eE]urem|[eE]urer|[eE]ures)(?:$|[^\p{L}])`)

// informal returns the first informal word of s, ignoring ICU and
// template placeholders.
func informal(s string) string {
	s = placeholderText.ReplaceAllString(s, " ")
	if m := informalWords.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

var placeholderText = regexp.MustCompile(`\{\{[^}]*\}\}|\{[A-Za-z0-9_]+\}`)

func (r *run) informalCatalogs() {
	for _, loc := range r.cfg.Locales {
		if !strings.HasPrefix(loc, "de") {
			continue
		}
		c := r.catalogs[loc]
		for _, key := range c.Order {
			e := c.Entries[key]
			if w := r.formalWord(r.rel(c.Path), e.Str); w != "" {
				r.add("sie", r.rel(c.Path), e.Line, "%q addresses the reader with %q; German copy uses Sie (SPEC-0009 D81)", clip(e.Str), w)
			}
		}
	}
}

// htmlTags are the tags and attributes of an HTML template line, which
// are no copy (dir="ltr" is not "dir").
var htmlTags = regexp.MustCompile(`<[^>]*>`)

func (r *run) informalFile(p string) {
	data, err := os.ReadFile(p) //nolint:gosec // a template of the repository
	if err != nil {
		return
	}
	html := strings.HasSuffix(p, ".html.tmpl")
	for i, line := range strings.Split(string(data), "\n") {
		if html {
			line = htmlTags.ReplaceAllString(line, " ")
		}
		if w := r.formalWord(r.rel(p), line); w != "" {
			r.add("sie", r.rel(p), i+1, "addresses the reader with %q; German copy uses Sie (SPEC-0009 D81)", w)
		}
	}
}

func lineOf(text string, pos int) int {
	if pos < 0 || pos > len(text) {
		return 0
	}
	return strings.Count(text[:pos], "\n") + 1
}
