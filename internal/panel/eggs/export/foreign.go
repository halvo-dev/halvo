package export

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/eggs/importer"
)

// The upstream documents, in upstream member order (behavior of
// Pterodactyl 1.12's and Pelican 1.0's exporters; ADR-0048 § Sources).
type (
	ptdlFile struct {
		Comment      string         `json:"_comment"`
		Meta         meta           `json:"meta"`
		ExportedAt   string         `json:"exported_at"`
		UUID         string         `json:"uuid"`
		Name         string         `json:"name"`
		Author       string         `json:"author"`
		Description  string         `json:"description"`
		Features     []string       `json:"features"`
		DockerImages object         `json:"docker_images"`
		FileDenylist []string       `json:"file_denylist"`
		Startup      string         `json:"startup"`
		Config       config         `json:"config"`
		Scripts      scripts        `json:"scripts"`
		Variables    []ptdlVariable `json:"variables"`
	}
	plcnFile struct {
		Comment         string         `json:"_comment"`
		Meta            meta           `json:"meta"`
		ExportedAt      string         `json:"exported_at"`
		Name            string         `json:"name"`
		Author          string         `json:"author"`
		UUID            string         `json:"uuid"`
		Description     string         `json:"description"`
		Image           *string        `json:"image"`
		Tags            []string       `json:"tags"`
		Features        []string       `json:"features"`
		DockerImages    object         `json:"docker_images"`
		FileDenylist    []string       `json:"file_denylist"`
		StartupCommands object         `json:"startup_commands"`
		Config          config         `json:"config"`
		Scripts         scripts        `json:"scripts"`
		Variables       []plcnVariable `json:"variables"`
	}
	meta struct {
		Version   string  `json:"version"`
		UpdateURL *string `json:"update_url"`
	}
	config struct {
		Files   string `json:"files"`
		Startup string `json:"startup"`
		Logs    string `json:"logs"`
		Stop    string `json:"stop"`
	}
	scripts struct {
		Installation installation `json:"installation"`
	}
	installation struct {
		Script     string `json:"script"`
		Container  string `json:"container"`
		Entrypoint string `json:"entrypoint"`
	}
	variable struct {
		Name         string `json:"name"`
		Description  string `json:"description"`
		EnvVariable  string `json:"env_variable"`
		DefaultValue string `json:"default_value"`
		UserViewable bool   `json:"user_viewable"`
		UserEditable bool   `json:"user_editable"`
	}
	// ptdlVariable has no sort: Pterodactyl writes every member to a database
	// column and has none for it. The position in the list is the order.
	ptdlVariable struct {
		variable
		Rules     string `json:"rules"`
		FieldType string `json:"field_type"`
	}
	plcnVariable struct {
		variable
		Rules []string `json:"rules"`
		Sort  int      `json:"sort"`
	}
)

// noInstallImage and noInstallShell fill the two members both panels
// require; without a script they are never used and the importer reads the
// block as "no install script".
const (
	noInstallImage = "ghcr.io/pterodactyl/installers:alpine"
	noInstallShell = "ash"
)

// Both panels refuse an egg without an author and without a stop command.
// Where Halvo's value does not fit, these take its place and the report
// names the field.
const (
	noAuthor = "unknown@example.invalid"
	noStop   = "^C"
)

func (x *exporter) pelican() bool { return x.opt.Format == FormatPLCNv3 }

func (x *exporter) foreign(in Input) any {
	updateURL := x.updateURL(in)
	d := in.Definition.Clone()
	d.Author = x.author(d.Author)
	if !x.pelican() && len(d.Tags) > 0 {
		x.lose(CodeFieldUnsupported, "/tags")
	}
	if !x.pelican() && in.Icon != nil {
		x.lose(CodeFieldUnsupported, iconPointer)
	}
	images := x.images(d.Images)
	declared := importer.NewVariables(x.sourceRules(d.Variables))
	startup := x.startup(d, declared)
	// Upstream runs every line in a shell and knows no mode; an importer reads
	// the mode from the lines, and every installer upstream is writable.
	shell := slices.ContainsFunc(startup, func(m member) bool {
		line, _ := m.value.(string)
		return declared.NeedsShell(line)
	})
	if shell != d.Shell() {
		x.lose(CodeFieldUnsupported, "/startup_mode")
	}
	if d.DefaultPort != importer.DefaultPort {
		x.lose(CodeFieldUnsupported, "/default_port")
	}
	cfg := config{Logs: "{}", Stop: x.stop(d.Stop)}
	if d.StopTimeoutSeconds != importer.DefaultStopTimeout {
		x.lose(CodeFieldUnsupported, "/stop_timeout_seconds")
	}
	if d.StartupTimeoutSeconds != importer.DefaultStartupTimeout {
		x.lose(CodeFieldUnsupported, "/startup_timeout_seconds")
	}
	cfg.Startup = x.started(d.Started)
	cfg.Files = x.files(d.ConfigFiles)
	inst := x.install(d.Install, d.WritableInstaller() == shell)
	vars := make([]variable, 0, len(d.Variables))
	rules := make([][]string, 0, len(d.Variables))
	for i, v := range d.Variables {
		if strings.TrimSpace(v.Name) == "" {
			x.lose(CodeFieldUnsupported, at("/variables", i)+"/name")
		}
		def := x.defaultOf(i, v)
		vars = append(vars, variable{Name: v.Name, Description: v.Description, EnvVariable: v.EnvName, DefaultValue: def,
			UserViewable: v.UserAccess != "hidden", UserEditable: v.UserAccess == "write"})
		rules = append(rules, x.rules(v.Rules, at("/variables", i)+"/rules"))
	}
	if d.Runtime != nil {
		x.lose(CodeFieldUnsupported, "/runtime")
	}

	if x.pelican() {
		f := plcnFile{Comment: "Egg exported by Halvo in the PLCN_v3 format.",
			Meta: meta{Version: importer.FormatPLCNv3, UpdateURL: updateURL}, ExportedAt: timestamp(in.ExportedAt),
			Name: d.Name, Author: d.Author, UUID: in.UUID, Description: d.Description, Image: in.Icon, Tags: d.Tags,
			Features: d.Features, DockerImages: images, FileDenylist: d.FileDenylist, StartupCommands: startup,
			Config: cfg, Scripts: scripts{inst}, Variables: []plcnVariable{}}
		for i, v := range vars {
			f.Variables = append(f.Variables, plcnVariable{variable: v, Rules: rules[i], Sort: i + 1})
		}
		return f
	}
	f := ptdlFile{Comment: "Egg exported by Halvo in the PTDL_v2 format.",
		Meta: meta{Version: importer.FormatPTDLv2, UpdateURL: updateURL}, ExportedAt: timestamp(in.ExportedAt),
		UUID: in.UUID, Name: d.Name, Author: d.Author, Description: d.Description, Features: d.Features,
		DockerImages: images, FileDenylist: d.FileDenylist, Config: cfg, Scripts: scripts{inst}, Variables: []ptdlVariable{}}
	if len(startup) > 0 {
		f.Startup, _ = startup[0].value.(string)
	}
	for i, v := range vars {
		f.Variables = append(f.Variables, ptdlVariable{variable: v, Rules: strings.Join(rules[i], "|"), FieldType: "text"})
	}
	return f
}

var email = regexp.MustCompile(`^[A-Za-z0-9_%+-]+(\.[A-Za-z0-9_%+-]+)*@[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)+$`)

// author returns an author the target accepts: Pterodactyl wants an e-mail
// address, Pelican any text.
func (x *exporter) author(a string) string {
	if (x.pelican() && strings.TrimSpace(a) != "") || (len(a) <= maxPtdlChars && email.MatchString(a)) {
		return a
	}
	x.lose(CodeFieldUnsupported, "/author")
	return noAuthor
}

func (x *exporter) images(list []format.Image) object {
	out := object{}
	for i, im := range list {
		if strings.TrimSpace(im.Label) == "" {
			x.lose(CodeFieldUnsupported, at("/images", i)+"/label") // the importer labels it with its reference
		}
		if im.JavaMajor != nil {
			x.lose(CodeFieldUnsupported, at("/images", i)+"/java_major")
		}
		out = append(out, member{im.Label, im.Ref})
	}
	return out
}

// Placeholders of a startup line: upstream expands only the environment
// there. In a config file upstream also knows the server.* and config.*
// keys. A key without an upstream form is missing (importer
// placeholderMap, in reverse).
var (
	startupKeys = map[string]string{
		"server.heap_mib": "SERVER_MEMORY", "server.container_port": "SERVER_PORT", "server.ip": "SERVER_IP",
	}
	configKeys = map[string]string{
		"server.heap_mib": "server.build.memory", "server.container_port": "server.build.default.port",
		"server.ip": "server.build.default.ip", "server.cpu_percent": "server.build.cpu",
		"server.disk_mib": "server.build.disk", "server.id": "server.uuid",
		"node.gateway_ipv4": "config.docker.interface",
	}
	// Pelican 1.0 names these differently. The empty ones have no form both
	// Pelican and the importer read (it has cpu_limit and disk_space).
	pelicanConfigKeys = map[string]string{
		"server.cpu_percent": "", "server.disk_mib": "",
		"server.container_port": "server.allocations.default.port", "server.ip": "server.allocations.default.ip",
	}
)

func startupKey(key string) (string, bool) {
	if env, ok := strings.CutPrefix(key, "var."); ok {
		return env, true
	}
	up, ok := startupKeys[key]
	return up, ok
}

func (x *exporter) configKey(key string) (string, bool) {
	env, isVar := strings.CutPrefix(key, "var.")
	if x.pelican() {
		if isVar {
			// Not server.build.env.: Pelican rewrites the old names by prefix,
			// so SERVER_PORT_QUERY would become another key.
			return "server.environment." + env, true
		}
		if up, ok := pelicanConfigKeys[key]; ok {
			return up, up != ""
		}
	} else if isVar {
		return "server.build.env." + env, true
	}
	up, ok := configKeys[key]
	return up, ok
}

// segment is literal text or a placeholder in upstream form.
type segment struct {
	text        string
	placeholder bool
}

// segments splits a valid template and maps its keys; ok is false if a key
// has no upstream form.
func segments(tpl string, key func(string) (string, bool)) (out []segment, ok bool) {
	for {
		lit, rest, found := strings.Cut(tpl, "{{")
		if lit != "" {
			out = append(out, segment{text: lit})
		}
		if !found {
			return out, true
		}
		k, after, _ := strings.Cut(rest, "}}")
		up, known := key(k)
		if !known {
			return nil, false
		}
		out = append(out, segment{"{{" + up + "}}", true})
		tpl = after
	}
}

var bareWord = regexp.MustCompile(`^[A-Za-z0-9._/:=+,@%-]+$`)

// word quotes one argv element for the upstream startup line, whose shell
// splits it into words again (the inverse of importer.Tokenize). A control
// character has no form there.
func word(segs []segment) (string, bool) {
	bare, plain := len(segs) > 0, true
	for _, s := range segs {
		if s.placeholder {
			continue
		}
		for i := range len(s.text) {
			if s.text[i] < 0x20 || s.text[i] == 0x7f {
				return "", false
			}
		}
		bare = bare && bareWord.MatchString(s.text)
		plain = plain && !strings.ContainsAny(s.text, "$`")
	}
	var b strings.Builder
	switch {
	case bare:
		for _, s := range segs {
			b.WriteString(s.text)
		}
	case plain:
		b.WriteByte('"')
		for _, s := range segs {
			if !s.placeholder {
				s.text = strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s.text)
			}
			b.WriteString(s.text)
		}
		b.WriteByte('"')
	default: // $ and ` are literal only in single quotes, placeholders only outside them
		for _, s := range segs {
			if s.placeholder {
				b.WriteString(`"` + s.text + `"`)
			} else {
				b.WriteString(`'` + strings.ReplaceAll(s.text, `'`, `'"'"'`) + `'`)
			}
		}
	}
	return b.String(), true
}

// argument is one argv element in upstream form; ok is false if it has none.
func argument(el string) (string, bool) {
	segs, ok := segments(el, startupKey)
	if !ok || el == format.SpliceJVMOpts {
		return "", false
	}
	return word(segs)
}

// shellLine is the line of a shell-mode command (SPEC-0002 D63) in upstream
// form. It is shell code already, so nothing is quoted. exact is false if a
// placeholder has no upstream form and is left out.
func shellLine(line string) (up string, exact bool) {
	exact = true
	segs, _ := segments(line, func(key string) (string, bool) {
		k, ok := startupKey(key)
		exact = exact && ok
		return k, true
	})
	var b strings.Builder
	for _, s := range segs {
		if !s.placeholder || s.text != "{{}}" {
			b.WriteString(s.text)
		}
	}
	return b.String(), exact
}

// sourceRules returns the rules of the variables as the file has them. The
// report gets nothing here; it lists the variables in their place.
func (x *exporter) sourceRules(vars []format.Variable) map[string][]string {
	silent, out := exporter{opt: x.opt}, map[string][]string{}
	for _, v := range vars {
		out[v.EnvName] = silent.rules(v.Rules, "")
	}
	return out
}

// startup returns the commands by label; PTDL_v2 has only the default one
// and no label for it.
func (x *exporter) startup(d format.Definition, declared *importer.Variables) object {
	out := object{}
	for i, c := range d.Startup {
		p := at("/startup", i)
		if i > 0 && !x.pelican() {
			x.lose(CodeStartupExtraDropped, p)
			continue
		}
		mark := len(x.report.Lossy)
		if (x.pelican() && strings.TrimSpace(c.Label) == "") || (!x.pelican() && c.Label != "Default") {
			x.lose(CodeFieldUnsupported, p+"/label")
		}
		var words []string
		for j, el := range c.Argv {
			w, ok := argument(el)
			if d.Shell() {
				w, ok = shellLine(el)
			} else if ok && declared.NeedsShell("x "+w) {
				// A variable for optional arguments: bare, the importer would
				// take the egg for one that needs a shell. In quotes it is one
				// argument for both panels too, also when it is empty.
				w = `"` + w + `"`
			}
			if ok || d.Shell() {
				words = append(words, w)
			}
			if !ok {
				x.lose(CodeFieldUnsupported, at(p+"/argv", j))
			}
		}
		line := strings.Join(words, " ")
		same := slices.ContainsFunc(out, func(m member) bool { return m.value == line }) // Pelican wants distinct commands
		if same || utf8.RuneCountInString(line) > maxStartupLineChars {
			x.report.Lossy = x.report.Lossy[:mark]
			x.lose(CodeFieldUnsupported, p)
			continue
		}
		out = append(out, member{c.Label, line})
	}
	return out
}

func (x *exporter) stop(s format.Stop) string {
	if s.Kind == "signal" && s.Signal != nil {
		switch *s.Signal {
		case "SIGINT":
			return "^C"
		case "SIGTERM", "SIGABRT", "SIGKILL":
			return "^" + *s.Signal
		}
	}
	limit := maxPtdlChars
	if x.pelican() {
		limit = maxPlcnStopChars
	}
	// A command that starts with ^ would be read as a signal.
	if s.Kind == "command" && s.Command != nil && !strings.HasPrefix(*s.Command, "^") &&
		strings.TrimSpace(*s.Command) != "" && utf8.RuneCountInString(*s.Command) <= limit {
		return *s.Command
	}
	x.lose(CodeStopUnrepresentable, "/stop")
	return noStop
}

func (x *exporter) started(s format.Started) string {
	done := []string{}
	for i, text := range s.Substrings {
		if strings.HasPrefix(text, "regex:") { // the daemons compile it
			x.lose(CodeFieldUnsupported, at("/started/substrings", i))
			continue
		}
		done = append(done, text)
	}
	for _, pattern := range s.Regexes { // the daemons compile them with the same engine
		done = append(done, "regex:"+pattern)
	}
	doc := object{{"done", done}}
	if len(done) == 1 {
		doc = object{{"done", done[0]}}
	}
	if s.StripAnsi {
		doc = append(doc, member{"strip_ansi", true})
	}
	return text(doc)
}

// text is the JSON text upstream stores in a config member.
func text(v any) string {
	b, err := marshal(v)
	if err != nil {
		return "{}" // unreachable: strings, numbers and booleans only
	}
	return string(b)
}

// files returns config.files. A file whose edits all lack an upstream form,
// or that no longer fits the importer's bound of the embedded JSON text, is
// left out as a whole.
func (x *exporter) files(list []format.ConfigFile) string {
	out := object{}
	size := len("{}")
	for i, f := range list {
		p := at("/config_files", i)
		if f.Parser == "toml" && !x.pelican() {
			x.lose(CodeParserUnsupported, p)
			continue
		}
		path, ok := f.Path, true
		if f.PathTemplate {
			path, ok = x.configTemplate(f.Path)
			ok = ok && format.HasPlaceholderOpen(path) // the importer knows a template by its placeholders
		}
		if !ok {
			x.lose(CodeFieldUnsupported, p)
			continue
		}
		mark := len(x.report.Lossy)
		find, bytes := x.find(f, p+"/edits")
		entry := object{{"parser", f.Parser}, {"find", find}}
		if !f.Create {
			entry = append(entry, member{"create_file", false})
		}
		grown := size + len(text(object{{path, entry}}))
		if len(find) == 0 || grown > importer.MaxEmbeddedBytes ||
			(importer.PatchBounded(f.Parser) && bytes > importer.MaxPatchEntryBytes) {
			x.report.Lossy = x.report.Lossy[:mark]
			x.lose(CodeFieldUnsupported, p)
			continue
		}
		size = grown
		out = append(out, member{path, entry})
	}
	return text(out)
}

// find maps the edits of one file to the upstream find object and returns
// the byte size of its keys and values. Upstream has one value, or one
// object of old and new values, per key.
func (x *exporter) find(f format.ConfigFile, p string) (object, int) {
	out := object{}
	used := map[string]bool{}
	size, count := 0, 0
	for j, e := range f.Edits {
		value, typed, ok := x.edit(f.Parser, e)
		when, hasWhen := condition(e)
		var group object
		if ok && used[e.Key] {
			// Another edit of the same key joins the previous one only if
			// both are conditional on different values.
			last := &out[len(out)-1]
			group, _ = last.value.(object)
			ok = last.key == e.Key && group != nil && hasWhen &&
				!slices.ContainsFunc(group, func(m member) bool { return m.key == when })
		}
		if !ok || (importer.PatchBounded(f.Parser) && count >= importer.MaxPatchEntries) {
			x.lose(CodeFieldUnsupported, at(p, j))
			continue
		}
		if !typed {
			x.lose(CodeFieldUnsupported, at(p, j)+"/type")
		}
		count++
		size += len(text(value))
		switch {
		case group != nil:
			size += len(when)
			out[len(out)-1].value = append(group, member{when, value})
		case hasWhen:
			size += len(e.Key) + len(when)
			out = append(out, member{e.Key, object{{when, value}}})
		default:
			size += len(e.Key)
			out = append(out, member{e.Key, value})
		}
		used[e.Key] = true
	}
	return out, size
}

var integerText = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,15})$`)

// condition returns the upstream form of the condition of e, if it has one.
func condition(e format.ConfigEdit) (string, bool) {
	switch {
	case e.WhenCurrentEquals != nil:
		return *e.WhenCurrentEquals, true
	case e.WhenCurrentMatches != nil:
		return "regex:" + *e.WhenCurrentMatches, true
	}
	return "", false
}

// conditional reports whether the upstream daemons check the condition of e:
// they take an empty one as none and a literal one with the prefix as a
// regular expression, ini, file and xml edits have no condition there, and
// only json and yaml edits know regular expressions.
func conditional(parser string, e format.ConfigEdit) bool {
	if e.WhenCurrentMatches != nil {
		return parser == "json" || parser == "yaml"
	}
	when := e.WhenCurrentEquals
	return when == nil || *when != "" && !strings.HasPrefix(*when, "regex:") && parser != "ini" && parser != "file" && parser != "xml"
}

// arrayKeyRe is the array path the upstream daemons read: one index, below
// which only member names follow.
var arrayKeyRe = regexp.MustCompile(`^[^\[\]\\]+\[\d+\](\.[^\[\]\\]+)?$`)

// upstreamKey reports whether the upstream daemons and the importer read key
// as this egg means it.
func upstreamKey(parser, key string) bool {
	if strings.HasPrefix(key, "regex:") {
		return false
	}
	if parser != "json" && parser != "yaml" {
		return true
	}
	return !strings.ContainsAny(key, "[]") || arrayKeyRe.MatchString(key)
}

// edit returns the upstream value of one edit, whether upstream infers the
// type that the edit names, and whether there is an upstream form at all.
func (x *exporter) edit(parser string, e format.ConfigEdit) (any, bool, bool) {
	value, ok := x.configTemplate(e.Value)
	if !ok || !upstreamKey(parser, e.Key) || strings.HasPrefix(e.Value, "regex:") || !conditional(parser, e) {
		return nil, false, false
	}
	switch e.Type {
	case "integer":
		if n, err := strconv.ParseInt(e.Value, 10, 64); err == nil && integerText.MatchString(e.Value) &&
			n <= format.MaxSafeInteger && n >= -format.MaxSafeInteger {
			return json.Number(e.Value), true, true
		}
	case "boolean":
		if e.Value == "true" || e.Value == "false" {
			return e.Value == "true", true, true
		}
	}
	return value, e.Type == "auto", true
}

// configTemplate returns a template of a config file in upstream form.
func (x *exporter) configTemplate(tpl string) (string, bool) {
	segs, ok := segments(tpl, x.configKey)
	var b strings.Builder
	for _, s := range segs {
		b.WriteString(s.text)
	}
	return b.String(), ok
}

// install returns the install script. sameRootfs is false if an importer would
// give the installer the other kind of root file system.
func (x *exporter) install(in *format.Install, sameRootfs bool) installation {
	if in == nil {
		return installation{Container: noInstallImage, Entrypoint: noInstallShell}
	}
	if strings.TrimSpace(in.Script) == "" {
		x.lose(CodeFieldUnsupported, "/install")
		return installation{Container: in.Image, Entrypoint: in.Shell}
	}
	if in.TimeoutSeconds != importer.DefaultInstallTimeout {
		x.lose(CodeFieldUnsupported, "/install/timeout_seconds")
	}
	if !sameRootfs {
		x.lose(CodeFieldUnsupported, "/install/rootfs")
	}
	return installation{Script: in.Script, Container: in.Image, Entrypoint: in.Shell}
}

// StartupText returns the start command of a server as one line with the
// placeholders of the Pterodactyl export, as the compatible API shows it
// (TASK-0531). A placeholder without a counterpart there is left out. It is a
// text to read: nothing is quoted, and nothing runs it.
func StartupText(argv []string) string {
	words := make([]string, 0, len(argv))
	for _, element := range argv {
		if line, _ := shellLine(element); line != "" {
			words = append(words, line)
		}
	}
	return strings.Join(words, " ")
}
