package importer

import (
	"slices"
	"strings"

	"github.com/halvo/halvo/internal/panel/eggs/format"
)

// Inheritance (D48). A source may take its configuration from another egg
// (config_from, config.extends) and its install script from one
// (copy_script_from). Halvo's eggs are self-contained: the importer copies the
// parts that the source leaves empty from Options.Parent, a stored egg, and
// later changes of the parent never reach the copy. A stored egg is complete,
// so an egg that inherits from an egg that inherits is imported with its
// already imported parent; the importer itself never follows a chain (S-07).

func nonNull(n *Node) bool {
	if n == nil || n.Kind == Null {
		return false
	}
	if n.Kind == String && n.Text == "" {
		return false
	}
	return true
}

func (t *translator) inheritsConfig() bool {
	return t.format != FormatHalvo && (nonNull(t.root.Get("config_from")) || nonNull(t.root.Get("config").Get("extends")))
}

func (t *translator) inheritsScript() bool {
	return t.format != FormatHalvo && nonNull(t.root.Get("copy_script_from"))
}

// inheritsStartup reports whether the startup commands come from the parent:
// the source has none, or only an empty line.
func (t *translator) inheritsStartup(own []startupEntry) bool {
	return t.parent != nil && t.inheritsConfig() &&
		!slices.ContainsFunc(own, func(e startupEntry) bool { return strings.TrimSpace(e.text) != "" })
}

// configSource is the member that names the parent of the configuration.
func (t *translator) configSource() string {
	if nonNull(t.root.Get("config_from")) {
		return "/config_from"
	}
	return "/config/extends"
}

func (t *translator) configParent() *Node {
	if n := t.root.Get("config_from"); nonNull(n) {
		return n
	}
	return t.root.Get("config").Get("extends")
}

// parentName is the parent in an issue detail, with the reference n that the
// source holds: mostly the number that the parent has in the other panel.
func parentName(n *Node) string {
	if n == nil || n.Text == "" {
		return "the parent egg"
	}
	return "the parent egg " + quote(n.Text)
}

// copyStartup copies the startup commands with their mode, which classify has
// taken from the parent already. The splice of a jvm egg needs a Java version
// for every image, which no source with a parent names.
func (t *translator) copyStartup(def *format.Definition) {
	if t.parent.JVM() {
		t.errorf(CodeInheritanceUnresolved, t.configSource(), "/startup", "The startup command of %s uses {{JVM_OPTS}}, which the source cannot take over; it needs a startup command of its own.", parentName(t.configParent()))
		return
	}
	p := t.parent.Clone()
	def.Startup, def.StartupMode = p.Startup, p.StartupMode
	for i, c := range def.Startup {
		for j, a := range c.Argv {
			t.checkInherited(def, a, t.configSource(), pointerIdx(pointerIdx("/startup", i)+"/argv", j))
		}
	}
	t.copied = append(t.copied, "the startup commands")
}

func (t *translator) copyFiles(def *format.Definition) {
	def.ConfigFiles = t.parent.Clone().ConfigFiles
	for i, f := range def.ConfigFiles {
		p := pointerIdx("/config_files", i)
		if f.PathTemplate {
			t.checkInherited(def, f.Path, t.configSource(), p+"/path")
		}
		for j, e := range f.Edits {
			t.checkInherited(def, e.Value, t.configSource(), pointerIdx(p+"/edits", j)+"/value")
		}
	}
	t.copied = append(t.copied, "the config files")
}

// inheritDenylist puts the denied files of the parent before those of the
// source, so that everything stays denied that either of them denies. In this
// list the last matching entry decides: an exception of the source (`!name`)
// could allow a file of the parent's list and is left out. A list beyond the
// limits is an error and never cut.
func (t *translator) inheritDenylist(def *format.Definition) {
	if t.parent == nil || !t.inheritsConfig() || len(t.parent.FileDenylist) == 0 {
		return
	}
	exception := func(e string) bool { return strings.HasPrefix(e, "!") }
	list := slices.Clone(t.parent.FileDenylist)
	repeats := !slices.ContainsFunc(list, exception) // then a second copy of an entry changes nothing
	var dropped []string
	for _, e := range def.FileDenylist {
		switch {
		case exception(e):
			dropped = append(dropped, e)
		case !repeats || !slices.Contains(list, e):
			list = append(list, e)
		}
	}
	def.FileDenylist = list
	t.copied = append(t.copied, "the denied files")
	t.infof(CodeInheritanceDropped, t.configSource(), "/file_denylist", "The first %d entries of the denied files come from the parent egg: %s.",
		len(t.parent.FileDenylist), quote(strings.Join(t.parent.FileDenylist, ", ")))
	if len(dropped) > 0 {
		t.warnf(CodeInheritanceDropped, "/file_denylist", "/file_denylist", "Exceptions among the denied files were dropped, because they could allow a file that the parent egg denies: %s.",
			quote(strings.Join(dropped, ", ")))
	}
	if !format.DenylistFits(list) {
		t.errorf(CodeLimitExceeded, "/file_denylist", "/file_denylist", "With the entries of the parent egg there are too many denied files (at most %d entries with %d path segments).",
			format.MaxDenylist, format.MaxDenylistSegments)
	}
}

// otherScriptParent reports a source that takes its install script from
// another egg than its configuration. An import has one parent, which stands
// for the configuration then.
func (t *translator) otherScriptParent() bool {
	return t.inheritsConfig() && t.inheritsScript() && t.configParent().Text != t.root.Get("copy_script_from").Text
}

// copyInstall copies the install script with its image, shell and time limit.
// The installer is writable if the parent's is or if the egg runs in shell
// mode, as for a script of the source.
func (t *translator) copyInstall(def *format.Definition) {
	if t.parent == nil || t.parent.Install == nil || t.otherScriptParent() {
		return // inheritance reports it
	}
	def.Install = t.parent.Clone().Install
	if t.shell {
		def.Install.Rootfs = new(format.RootfsWritable)
	}
}

// checkInherited reports the variables of a copied template that the source
// does not declare. Variables are not inherited.
func (t *translator) checkInherited(def *format.Definition, tpl, src, tgt string) {
	keys, _ := format.Placeholders(tpl, func(string) bool { return true })
	for i, key := range keys {
		name, isVar := strings.CutPrefix(key, "var.")
		if _, declared := def.Variable(name); isVar && !declared && !slices.Contains(keys[:i], key) {
			t.errorf(CodePlaceholderUnknown, src, tgt, "A part copied from the parent egg reads the variable %s, which the source does not declare.", quote(name))
		}
	}
}

// inheritance reports what became of config_from, config.extends and
// copy_script_from (D48): what was copied, what the source had itself, and as
// an error what is missing.
func (t *translator) inheritance(def *format.Definition, c config) {
	ownConfig := func() bool {
		stop, _ := c.stop.Str()
		done := c.startup.Get("done")
		hasDone := done != nil && ((done.Kind == String && done.Text != "") || (done.Kind == Array && len(done.Items) > 0))
		_, hasStartup := t.root.Get("startup").Str()
		if t.format == FormatPLCNv3 {
			sc := t.root.Get("startup_commands")
			hasStartup = sc != nil && sc.Kind == Object && len(sc.Keys) > 0
		}
		return stop != "" && hasDone && hasStartup
	}
	missing := ""
	if t.parent == nil {
		missing = " The files that its parent denies are only taken over if it is imported with its parent egg."
		if len(def.ConfigFiles) == 0 {
			missing = " It has no config files of its own; those of its parent and the files that its parent denies are only taken over if it is imported with its parent egg."
		}
	}
	for _, m := range []struct {
		src  string
		node *Node
	}{{"/config_from", t.root.Get("config_from")}, {"/config/extends", c.extends}} {
		if !nonNull(m.node) {
			continue
		}
		switch {
		case len(t.copied) > 0:
			t.infof(CodeInheritanceDropped, m.src, "", "Copied from the parent egg: %s. Later changes of the parent do not reach this egg.", strings.Join(t.copied, ", "))
		case t.parent != nil || ownConfig():
			t.warnf(CodeInheritanceDropped, m.src, "", "The egg inherits its configuration from %s; Halvo imports it self-contained with its own values.%s", parentName(m.node), missing)
		default:
			t.errorf(CodeInheritanceUnresolved, m.src, "", "The egg inherits its configuration from %s but lacks its own stop, startup or started detection. Import it with its parent egg.", parentName(m.node))
		}
	}
	if !t.inheritsScript() {
		return
	}
	from := t.root.Get("copy_script_from")
	script, _ := t.root.Get("scripts").Get("installation").Get("script").Str()
	switch {
	case strings.TrimSpace(script) != "":
		t.warnf(CodeInheritanceDropped, "/copy_script_from", "", "The egg inherits its install script; Halvo imports its own script.")
	case def.Install != nil:
		t.infof(CodeInheritanceDropped, "/copy_script_from", "/install", "Copied from the parent egg: the install script with its image and shell. Later changes of the parent do not reach this egg.")
	case t.otherScriptParent():
		t.errorf(CodeInheritanceUnresolved, "/copy_script_from", "/install", "The egg takes its configuration from %s and its install script from %s, but an import has one parent. The script was not copied; add it before you save the egg.",
			parentName(t.configParent()), parentName(from))
	case t.parent != nil:
		t.errorf(CodeInheritanceUnresolved, "/copy_script_from", "/install", "The egg inherits its install script from %s, but the chosen parent has none.", parentName(from))
	default:
		t.errorf(CodeInheritanceUnresolved, "/copy_script_from", "/install", "The egg inherits its install script from %s but has none of its own. Import it with its parent egg.", parentName(from))
	}
}
