package servers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/db"
	"github.com/halvo/halvo/internal/panel/platform/icon"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers/store"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/units"
)

// Egg values of the deprecated Server.egg field (D30).
const (
	EggTestServer = "halvo-test-server"
	EggByID       = "egg_id"
)

// Install states (SPEC-0002 § Behavior 5.5).
const (
	InstallPending   = "pending"
	InstallRunning   = "running"
	InstallSucceeded = "succeeded"
	InstallFailed    = "failed"
	InstallSkipped   = "skipped"
)

// Limits of server specs and install results (D39, § Contract delta).
const (
	mib          = 1 << 20
	MaxSpecBytes = 1 << 20
	// P2: reserve more than the maximum wire size of 16 access entries,
	// 64 protected tuples, the panel origins, the daemon settings and the
	// revision/base fields in every snapshot.
	NodeSettingsReserveBytes = 32 << 10
	MaxTailLines             = 200
	MaxTailBytes             = 8 << 10
	InstallExpiry            = 72 * time.Hour
	ReinstallExpiry          = 5 * time.Minute
	testServerImage          = "Test server"
	testServerStartup        = "Default"
	defaultLegacyPort        = 25565
	errIncompatibleText      = "The update would leave a server of this egg invalid"
)

// EggSource is the eggs module as the servers module needs it.
type EggSource interface {
	Load(ctx context.Context, dbtx db.DBTX, eggID string) (eggs.Egg, error)
	LockForShare(ctx context.Context, tx pgx.Tx, eggID string) (eggs.Egg, error)
	EnsureTestServerEgg(ctx context.Context, tx pgx.Tx) (eggs.Egg, error)
	// LoadIcon returns eggs.ErrNoIcon for an egg without an icon; IconTimes
	// omits it.
	LoadIcon(ctx context.Context, dbtx db.DBTX, eggID string) (icon.Icon, error)
	IconTimes(ctx context.Context, dbtx db.DBTX, eggIDs []string) (map[string]time.Time, error)
}

func imageOf(def format.Definition, label string) format.Image {
	for _, im := range def.Images {
		if im.Label == label {
			return im
		}
	}
	return def.Images[0]
}

// specImage is the image a server runs: its admin-set custom image
// (SPEC-0005 D26), else the image of its label.
func specImage(def format.Definition, srv Server) string {
	if srv.CustomImage != nil {
		return *srv.CustomImage
	}
	return imageOf(def, srv.ImageLabel).Ref
}

func startupOf(def format.Definition, label string) format.StartupCommand {
	for _, c := range def.Startup {
		if c.Label == label {
			return c
		}
	}
	return def.Startup[0]
}

// lockedDefinition locks the server's egg FOR SHARE in tx and returns its
// definition (the migrated test-server egg for an M1-era row whose egg row
// is missing).
func (s *Service) lockedDefinition(ctx context.Context, tx pgx.Tx, srv Server) (format.Definition, error) {
	if s.Eggs == nil {
		return format.Definition{}, errors.New("servers: eggs module not wired")
	}
	e, err := s.Eggs.LockForShare(ctx, tx, srv.EggID)
	if err != nil {
		if srv.EggID == eggs.TestServerEggID && problem.CodeOf(err) == apierrors.NotFound {
			return format.TestServer(), nil
		}
		return format.Definition{}, err
	}
	return e.Definition, nil
}

// currentDefinition is lockedDefinition for a server ref that was read before
// the transaction. The server may have got another egg since then, and only
// then can its old egg be deleted, which is a conflict like any other egg
// change, not a missing server.
func (s *Service) currentDefinition(ctx context.Context, tx pgx.Tx, ref Server) (format.Definition, error) {
	def, err := s.lockedDefinition(ctx, tx, ref)
	if problem.CodeOf(err) != apierrors.NotFound {
		return def, err
	}
	cur, loadErr := s.lockAndLoad(ctx, tx, ref.ID)
	if loadErr != nil {
		return format.Definition{}, loadErr
	}
	if cur.EggID != ref.EggID {
		return format.Definition{}, problem.New(apierrors.Conflict, "The server changed; reload it and retry.")
	}
	return format.Definition{}, err
}

func (s *Service) variableValues(ctx context.Context, dbtx db.DBTX, srv Server, def format.Definition) (map[string]string, error) {
	rows, err := store.New(dbtx).ServerVariables(ctx, srv.ID)
	if err != nil {
		return nil, dbErr("server variables", err)
	}
	stored := map[string]string{}
	for _, r := range rows {
		stored[r.EnvName] = r.Value
	}
	return withDefaults(def, stored), nil
}

// withDefaults returns the value of every declared variable, the default of
// the egg where the server has none.
func withDefaults(def format.Definition, stored map[string]string) map[string]string {
	out := make(map[string]string, len(def.Variables))
	for _, v := range def.Variables {
		val, ok := stored[v.EnvName]
		if !ok {
			val = v.Default
		}
		out[v.EnvName] = val
	}
	return out
}

var stopSignals = map[string]daemonv1.StopSignal{
	"SIGTERM": daemonv1.StopSignal_STOP_SIGNAL_SIGTERM,
	"SIGINT":  daemonv1.StopSignal_STOP_SIGNAL_SIGINT,
	"SIGABRT": daemonv1.StopSignal_STOP_SIGNAL_SIGABRT,
	"SIGKILL": daemonv1.StopSignal_STOP_SIGNAL_SIGKILL,
}

// stopMethod returns the stop of a spec. A stop this panel does not know is
// an error: a server must never run with a stop that means nothing.
func stopMethod(s format.Stop) (*daemonv1.StopMethod, error) {
	switch {
	case s.Kind == format.StopSignal && s.Signal != nil:
		if signal, ok := stopSignals[*s.Signal]; ok {
			return &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Signal{Signal: signal}}, nil
		}
	case s.Kind == format.StopCommand && s.Command != nil:
		return &daemonv1.StopMethod{Method: &daemonv1.StopMethod_StdinCommand{StdinCommand: *s.Command}}, nil
	case s.Kind == format.StopNative:
		return &daemonv1.StopMethod{Method: &daemonv1.StopMethod_Native{Native: &daemonv1.NativeStop{}}}, nil
	}
	return nil, fmt.Errorf("servers: the egg has an unknown stop of kind %q", s.Kind)
}

// configParsers maps the egg format's parsers to NodeLink. Both supported
// versions know the ini, xml and toml editors (SPEC-0014 D58).
var configParsers = map[string]daemonv1.ConfigParser{
	"properties": daemonv1.ConfigParser_CONFIG_PARSER_PROPERTIES,
	"file":       daemonv1.ConfigParser_CONFIG_PARSER_FILE,
	"json":       daemonv1.ConfigParser_CONFIG_PARSER_JSON,
	"yaml":       daemonv1.ConfigParser_CONFIG_PARSER_YAML,
	"ini":        daemonv1.ConfigParser_CONFIG_PARSER_INI,
	"xml":        daemonv1.ConfigParser_CONFIG_PARSER_XML,
	"toml":       daemonv1.ConfigParser_CONFIG_PARSER_TOML,
}

var valueTypes = map[string]daemonv1.ConfigValueType{
	"string":  daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_STRING,
	"integer": daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_INTEGER,
	"boolean": daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_BOOLEAN,
	"auto":    daemonv1.ConfigValueType_CONFIG_VALUE_TYPE_AUTO,
}

var installShells = map[string]daemonv1.InstallShell{
	"bash": daemonv1.InstallShell_INSTALL_SHELL_BASH,
	"ash":  daemonv1.InstallShell_INSTALL_SHELL_ASH,
	"sh":   daemonv1.InstallShell_INSTALL_SHELL_SH,
}

// BuildSpec builds the ServerSpec of a server from its egg (§ Contract
// delta → NodeLink): the argv templates and image of its labels, the
// variable values, the hidden variables' keys, config files, the install
// spec, started detection and the container port. Templates are passed
// through unrendered (D2), the one line of a shell-mode egg too (D65).
func BuildSpec(srv Server, def format.Definition, values map[string]string) (*daemonv1.ServerSpec, error) {
	spec := &daemonv1.ServerSpec{
		ServerId:              srv.ID,
		Generation:            uint64(srv.Generation), //nolint:gosec // generation >= 1 (check constraint)
		Image:                 specImage(def, srv),
		StartupArgv:           startupArgv(def, srv),
		Environment:           map[string]string{},
		Limits:                protoLimits(srv.Limits),
		StopTimeoutSeconds:    uint32(def.StopTimeoutSeconds),    //nolint:gosec // 1..600 (validated)
		StartupTimeoutSeconds: uint32(def.StartupTimeoutSeconds), //nolint:gosec // 1..600 (validated)
		Started: &daemonv1.StartedDetection{
			Substrings: slices.Clone(def.Started.Substrings), Regexes: slices.Clone(def.Started.Regexes),
			StripAnsi: def.Started.StripAnsi,
		},
		ContainerPort:     uint32(srv.ContainerPort), //nolint:gosec // 1024..65535 (check constraint)
		RedactedVariables: []string{},
	}
	var err error
	if spec.Stop, err = stopMethod(def.Stop); err != nil {
		return nil, err
	}
	for _, v := range def.Variables {
		spec.Environment[v.EnvName] = values[v.EnvName]
		if v.UserAccess == "hidden" {
			spec.RedactedVariables = append(spec.RedactedVariables, v.EnvName)
		}
	}
	for _, f := range def.ConfigFiles {
		cf := &daemonv1.ConfigFile{Path: f.Path, PathTemplate: f.PathTemplate, Parser: configParsers[f.Parser], Create: f.Create}
		for _, e := range f.Edits {
			cf.Edits = append(cf.Edits, &daemonv1.ConfigEdit{Key: e.Key, Value: e.Value, Type: valueTypes[e.Type],
				WhenCurrentEquals: e.WhenCurrentEquals, WhenCurrentMatches: e.WhenCurrentMatches})
		}
		spec.ConfigFiles = append(spec.ConfigFiles, cf)
	}
	if in := def.Install; in != nil && !srv.SkipInstall {
		spec.Install = &daemonv1.InstallSpec{Image: in.Image, Shell: installShells[in.Shell], Script: in.Script,
			TimeoutSeconds: uint32(in.TimeoutSeconds)} //nolint:gosec // 60..3600 (validated)
	}
	addEggMode(spec, def)
	// SPEC-0013 D10, D11 (TASK-0123): the egg's feature ids, unique, in
	// enum order (≤ 5 by the egg format).
	spec.Features = specFeatures(def.Features)
	// SPEC-0014 D15, D36 (TASK-0136): the egg's file denylist on every
	// create and sync (≤ 128 patterns of ≤ 255 bytes by the egg format,
	// within ServerSpec's 256 × 512); crash policy and IO weight come from
	// the server row (addRuntimeSpec). A v1.9 node gets none of them
	// (ForContract, D56).
	spec.FileDenylist = slices.Clone(def.FileDenylist)
	// SPEC-0004: runtime, CPU placement (without the dedicated CPUs, which
	// ServerSpec adds from the node) and the JVM settings.
	addResources(spec, srv, def, nil, infra.Resources{})
	if n := proto.Size(&daemonv1.GetServerResponse{Server: spec, NodeSettings: ProtoSettings(infra.Settings{})}); n+NodeSettingsReserveBytes > MaxSpecBytes {
		return nil, fmt.Errorf("servers: spec of %s is %d bytes, over %s", srv.ID, n, units.Bound(MaxSpecBytes))
	}
	return spec, nil
}

// CountServers implements eggs.ServerHooks.
func (s *Service) CountServers(ctx context.Context, dbtx db.DBTX, eggIDs []string) (map[string]int64, error) {
	rows, err := store.New(dbtx).CountServersByEggs(ctx, eggIDs)
	if err != nil {
		return nil, dbErr("count servers", err)
	}
	out := map[string]int64{}
	for _, r := range rows {
		out[r.EggID] = r.N
	}
	return out, nil
}

// ApplyEggUpdate implements eggs.ServerHooks (D17): every server of the egg
// is locked; a stored value that no longer validates, or that is too costly to
// check (checkStoredValues), refuses the update with egg_update_incompatible,
// a server on a node that cannot run the new definition with
// feature_unavailable (D72); a server's own startup line that the new
// definition does not allow refuses it too (TASK-0535); removed labels fall
// back to the first entry; new variables get their default; every generation
// increments.
func (s *Service) ApplyEggUpdate(ctx context.Context, tx pgx.Tx, eggID string, old, def format.Definition) error {
	q := store.New(tx)
	rows, err := q.ServersOfEggForUpdate(ctx, &eggID)
	if err != nil {
		return dbErr("lock servers of egg", err)
	}
	if len(rows) == 0 {
		return nil
	}
	if err := s.requireEggOnServers(ctx, tx, rows, def); err != nil {
		return err
	}
	// Review M2 (D41): an egg update bumps the generation of every server of
	// the egg, which would turn an open resource update's success into an
	// outdated one that the next start silently reverts. The servers are
	// locked, so no new update can start meanwhile.
	if n, err := q.OpenUpdatesOfEgg(ctx, &eggID); err != nil {
		return dbErr("open resource updates", err)
	} else if n > 0 {
		// SPEC-0004 D88: the contract declares server_busy for this case.
		return problem.New(apierrors.ServerBusy, "A resource update of a server of this egg is still open; retry when it has finished.")
	}
	if err := checkOwnStartupLines(ctx, tx, eggID, def); err != nil {
		return err
	}
	vals, err := q.VariablesOfEgg(ctx, eggID)
	if err != nil {
		return dbErr("variables of egg", err)
	}
	stored := map[string]map[string]string{}
	for _, v := range vals {
		if stored[v.ServerID] == nil {
			stored[v.ServerID] = map[string]string{}
		}
		stored[v.ServerID][v.EnvName] = v.Value
	}
	servers := make([]string, 0, len(rows))
	for _, r := range rows {
		servers = append(servers, r.ID)
	}
	if err := checkStoredValues(format.NewStoredValues(), servers, stored, old, def); err != nil {
		return err
	}
	// Each server is written once: a second update would check its foreign
	// keys again and lock the nodes of all servers of the egg in no order
	// (doc.go).
	same := make([]string, 0, len(rows))
	for _, r := range rows {
		for _, decl := range def.Variables {
			if _, ok := stored[r.ID][decl.EnvName]; ok {
				continue
			}
			if err := q.InsertServerVariable(ctx, store.InsertServerVariableParams{ServerID: r.ID, EggID: eggID, EnvName: decl.EnvName, Value: decl.Default}); err != nil {
				return dbErr("insert server variable", err)
			}
		}
		img, start := deref(r.ImageLabel), deref(r.StartupLabel)
		newImg, newStart := imageOf(def, img).Label, startupOf(def, start).Label
		if newImg == img && newStart == start {
			same = append(same, r.ID)
		} else if err := q.SetServerLabels(ctx, store.SetServerLabelsParams{ID: r.ID, ImageLabel: &newImg, StartupLabel: &newStart}); err != nil {
			return dbErr("set labels", err)
		}
	}
	return dbErr2("bump generation", q.BumpGenerations(ctx, same))
}

// checkStoredValues checks what the servers of an egg have against its new
// definition, and the defaults of new variables. It runs inside the transaction
// of the update, because the values must not change before the commit, and so
// has a bound of its own (S-07, format.MaxStoredWork). A value whose rules stay
// the same was checked when it was stored and is left out: the bound never
// stops an update that has nothing to do with it.
func checkStoredValues(values *format.Values, servers []string, stored map[string]map[string]string, old, def format.Definition) error {
	sameRules := map[string]bool{}
	for _, decl := range def.Variables {
		before, ok := old.Variable(decl.EnvName)
		sameRules[decl.EnvName] = ok && before.Rules.Equal(decl.Rules)
	}
	for _, id := range servers {
		for _, decl := range def.Variables {
			what := "variable"
			value, ok := stored[id][decl.EnvName]
			if !ok {
				what, value = "new variable", decl.Default
			} else if sameRules[decl.EnvName] {
				continue
			}
			switch err := values.Check(decl.Rules, value); {
			case errors.Is(err, format.ErrValueCost):
				return problem.New(apierrors.EggUpdateIncompatible, fmt.Sprintf(
					"The new patterns of variable %s are too costly to check the values of all servers of this egg (stopped at server %s).", decl.EnvName, id))
			case err != nil:
				return problem.New(apierrors.EggUpdateIncompatible, errIncompatibleText+fmt.Sprintf(" (server %s, %s %s).", id, what, decl.EnvName))
			}
		}
	}
	return nil
}

// valueCheck checks the values of one request and collects its field errors.
type valueCheck struct {
	values *format.Values
	fields []problem.FieldError
	costly string // the first variable whose value is beyond the bound
}

func newValueCheck() *valueCheck { return &valueCheck{values: format.NewValues()} }

// check adds a field error at pointer unless value passes the rules of decl.
func (c *valueCheck) check(decl format.Variable, value, pointer string) bool {
	err := c.values.Check(decl.Rules, value)
	if err != nil {
		c.refuse(decl.EnvName, pointer, err)
	}
	return err == nil
}

func (c *valueCheck) refuse(env, pointer string, err error) {
	c.fields = append(c.fields, problem.Field(pointer, apierrors.ValidationFailed))
	if c.costly == "" && errors.Is(err, format.ErrValueCost) {
		c.costly = env
	}
}

// err is the 422 of the request, or nil.
func (c *valueCheck) err() error {
	if len(c.fields) == 0 {
		return nil
	}
	p := problem.Validation(c.fields...)
	if c.costly != "" {
		p.Detail = "The value of variable " + c.costly + " is too long for the patterns of its egg."
	}
	return p
}

// LockServersOfEgg implements eggs.ServerHooks.
func (s *Service) LockServersOfEgg(ctx context.Context, tx pgx.Tx, eggID string) error {
	_, err := store.New(tx).ServersOfEggForUpdate(ctx, &eggID)
	return dbErr2("lock servers of egg", err)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func dbErr2(op string, err error) error {
	if err == nil {
		return nil
	}
	return dbErr(op, err)
}

// boundTail keeps the last lines of an install tail within D39's bounds
// (≤ 200 lines, ≤ 8 KiB, valid UTF-8 without NUL bytes, which jsonb refuses);
// it reports whether it cut.
func boundTail(lines []string) ([]string, bool) {
	cut := false
	out := make([]string, 0, min(len(lines), MaxTailLines))
	total := 0
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.ReplaceAll(strings.ToValidUTF8(lines[i], "�"), "\x00", "�")
		if len(out) == MaxTailLines || total+len(l) > MaxTailBytes {
			cut = true
			break
		}
		total += len(l)
		out = append(out, l)
	}
	slices.Reverse(out)
	return out, cut
}

func tailJSON(lines []string) []byte {
	if lines == nil {
		lines = []string{}
	}
	b, _ := json.Marshal(lines) //nolint:errchkjson // []string
	return b
}

func parseTail(b []byte) []string {
	var out []string
	if len(b) == 0 || json.Unmarshal(b, &out) != nil || out == nil {
		return []string{}
	}
	return out
}

// resolveEgg reads the server's egg under a share lock (D30 combinations)
// and fills the egg fields of srv: labels and container port (defaulted
// and checked), install_state, and the effective variable values per
// § Variable semantics (§ Behavior 5.2).
func (s *Service) resolveEgg(ctx context.Context, tx pgx.Tx, in CreateInput, srv *Server) ([]VariableInput, format.Definition, error) {
	var e eggs.Egg
	var err error
	if in.EggID == nil {
		e, err = s.Eggs.EnsureTestServerEgg(ctx, tx)
	} else {
		e, err = s.Eggs.LockForShare(ctx, tx, *in.EggID)
	}
	if err != nil {
		return nil, format.Definition{}, err
	}
	def := e.Definition
	srv.EggID = e.ID
	c := newValueCheck()
	srv.ImageLabel = def.Images[0].Label
	if in.ImageLabel != nil {
		if !slices.ContainsFunc(def.Images, func(im format.Image) bool { return im.Label == *in.ImageLabel }) {
			c.fields = append(c.fields, problem.Field("/image_label", apierrors.ValidationFailed))
		}
		srv.ImageLabel = *in.ImageLabel
	}
	srv.StartupLabel = def.Startup[0].Label
	if in.StartupLabel != nil {
		if !slices.ContainsFunc(def.Startup, func(c format.StartupCommand) bool { return c.Label == *in.StartupLabel }) {
			c.fields = append(c.fields, problem.Field("/startup_label", apierrors.ValidationFailed))
		}
		srv.StartupLabel = *in.StartupLabel
	}
	c.fields = append(c.fields, checkStartupCommand(def, in.StartupCommand)...)
	if in.CustomImage != nil && !format.ValidImageRef(*in.CustomImage) {
		c.fields = append(c.fields, problem.Field("/custom_image", apierrors.ValidationFailed))
	}
	if in.IOWeight != nil && (*in.IOWeight < MinIOWeight || *in.IOWeight > MaxIOWeight) {
		c.fields = append(c.fields, problem.Field("/io_weight", apierrors.ValidationFailed))
	}
	srv.ContainerPort = int32(def.DefaultPort) //nolint:gosec // 1024..65535 (validated)
	if in.ContainerPort != nil {
		srv.ContainerPort = *in.ContainerPort
	}
	srv.InstallState = InstallPending
	if in.SkipInstall || def.Install == nil {
		srv.InstallState = InstallSkipped
	}
	given := map[string]bool{}
	values := make([]VariableInput, 0, len(def.Variables))
	for i, v := range in.Variables {
		ptr := fmt.Sprintf("/variables/%d", i)
		decl, ok := def.Variable(v.EnvName)
		if !ok || given[v.EnvName] {
			c.fields = append(c.fields, problem.Field(ptr+"/env_name", apierrors.ValidationFailed))
			continue
		}
		c.check(decl, v.Value.Reveal(), ptr+"/value")
		given[v.EnvName] = true
		values = append(values, v)
	}
	for _, decl := range def.Variables {
		if given[decl.EnvName] {
			continue
		}
		if !c.check(decl, decl.Default, "/variables") { // a required variable ends up empty
			continue
		}
		values = append(values, VariableInput{EnvName: decl.EnvName, Value: secret.New(decl.Default)})
	}
	if err := c.err(); err != nil {
		return nil, format.Definition{}, err
	}
	return values, def, nil
}
