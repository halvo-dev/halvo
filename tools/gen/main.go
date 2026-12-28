// Command gen regenerates Go bindings from the repository's contracts.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
}

func run() (err error) {
	if len(os.Args) == 2 && os.Args[1] == "-catalogs" {
		return generateCatalogs()
	}
	if len(os.Args) != 1 {
		return fmt.Errorf("usage: go run ./tools/gen")
	}
	// The repository root: generation owns gen/ and the generated sources of
	// the three web packages (output.go).
	root, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return regenerate(root, generateStaged)
}

func generateStaged(stage *os.Root) error {
	// Re-execute our own binary directly: the deadline kills the parser,
	// rather than only a go-run wrapper.
	self, err := os.Executable()
	if err != nil {
		return err
	}
	return runSteps(stage, generationSteps(self))
}

// step is one external generator, bounded by its own deadline.
type step struct {
	timeout time.Duration
	build   func(context.Context) *exec.Cmd
}

// stagedSchemaTS is the openapi-typescript output, relative to the
// web/api-client package directory pnpm exec runs in. It is staged like every
// other output, so a failing TS generation publishes nothing.
const stagedSchemaTS = "../../" + stageName + "/web/api-client/src/schema.ts"

// stagedDaemonSchemaTS is the File API counterpart (SPEC-0003 D22).
const stagedDaemonSchemaTS = "../../" + stageName + "/web/api-client/src/daemon-schema.ts"

// generationSteps lists every generator in order; all of them write only
// into the staging directory.
func generationSteps(self string) []step {
	return []step{
		{5 * time.Second, func(ctx context.Context) *exec.Cmd { return catalogProcess(ctx, self) }},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "oapi-codegen", "-config", "tools/gen/oapi-codegen.yaml", "contracts/openapi/panel.yaml")
		}},
		// The daemon File API (SPEC-0003 D22), validated by the catalog step.
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "oapi-codegen", "-config", "tools/gen/oapi-codegen-daemon.yaml", daemonOpenAPI)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "lint", "--config", "tools/gen/buf.yaml")
		}},
		// TASK-0003's node_link.proto is the baseline; M1 only adds to it.
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", "tools/gen/breaking")
		}},
		// SPEC-0002's frozen node_link.proto (TASK-0016): its field numbers
		// win (SPEC-0003 D36), so SPEC-0003 only adds to it.
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0002Baseline)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", "tools/gen/breaking-spec0003")
		}},
		// SPEC-0004's frozen node_link.proto (TASK-0030): SPEC-0005 only adds to it.
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0004Baseline)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0005Baseline)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0006Baseline)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0007Baseline)
		}},
		// SPEC-0008's frozen node_link.proto (integration/m5): SPEC-0009 only adds to it.
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0008Baseline)
		}},
		// SPEC-0009's frozen v1.8 (TASK-0080 on integration/m5 at cdab690):
		// SPEC-0010 amends it additively (SPEC-0010 D46).
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0009Baseline)
		}},
		// SPEC-0010's frozen v1.8 (TASK-0090 on integration/m5): SPEC-0011's
		// v1.9 only adds to it (SPEC-0011 D39).
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0010Baseline)
		}},
		// SPEC-0011's frozen v1.9 (TASK-0103): SPEC-0012 amends it additively
		// (SPEC-0012 D41).
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0011Baseline)
		}},
		// SPEC-0012's frozen v1.9 amendment (TASK-0111): SPEC-0013 amends it
		// additively (SPEC-0013 D28).
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0012Baseline)
		}},
		// SPEC-0013's frozen v1.9 amendment (TASK-0120): SPEC-0014's v1.10
		// only adds to it (SPEC-0014 D55).
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "breaking", "--config", "tools/gen/buf.yaml", "--against", spec0013Baseline)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "go", "tool", "-modfile=tools/gen/toolchain.mod", "buf", "generate", "--config", "tools/gen/buf.yaml", "--template", "tools/gen/buf.gen.yaml")
		}},
		// The TS client types (needs pnpm install): the daemon File API, then
		// the panel API.
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "pnpm", "--dir", "web/api-client", "exec", "openapi-typescript", "../../"+daemonOpenAPI, "--output", stagedDaemonSchemaTS)
		}},
		{5 * time.Minute, func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "pnpm", "--dir", "web/api-client", "exec", "openapi-typescript", "../../contracts/openapi/panel.yaml", "--output", stagedSchemaTS)
		}},
	}
}

func runSteps(stage *os.Root, steps []step) error {
	for _, directory := range []string{"openapi", "daemonapi"} {
		if err := stage.MkdirAll(directory, 0o750); err != nil {
			return err
		}
	}
	for _, s := range steps {
		if err := command(s.timeout, s.build); err != nil {
			return err
		}
	}
	return nil
}

// executable is the trusted path returned by os.Executable, never catalog data.
func catalogProcess(ctx context.Context, executable string) *exec.Cmd {
	return exec.CommandContext(ctx, executable, "-catalogs")
}

func command(timeout time.Duration, build func(context.Context) *exec.Cmd) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := build(ctx)
	configureProcess(cmd)
	cmd.WaitDelay = time.Second
	if cmd.Stdout == nil {
		cmd.Stdout = os.Stdout
	}
	if cmd.Stderr == nil {
		cmd.Stderr = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run %v: %w", cmd.Args, errors.Join(err, ctx.Err()))
	}
	return nil
}

// contractInputs are the contract files validated and rendered in the
// deadline-bounded catalog process, and the M1 baseline they must extend.
type contractInputs struct {
	errors, permissions, openAPI, ws io.Reader
	template, vectors                io.Reader
	daemonOpenAPI                    io.Reader
	jvm                              io.Reader
	baseline                         baselineInputs
	// spec0002 is SPEC-0002's frozen contract (TASK-0016), which SPEC-0003
	// extends additively (SPEC-0003 D36).
	spec0002 baselineInputs
	spec0003 baselineInputs
	// spec0004 is SPEC-0004's frozen contract (TASK-0030), which SPEC-0005
	// extends additively.
	spec0004                             baselineInputs
	spec0005                             baselineInputs
	backup                               [7]io.Reader
	spec0005Daemon                       io.Reader
	spec0006                             baselineInputs
	spec0006Daemon                       io.Reader
	spec0007                             baselineInputs
	spec0007Daemon                       io.Reader
	activity, activityFixtures, settings io.Reader
	spec0008                             baselineInputs
	spec0008Daemon                       io.Reader
	// access is the SPEC-0009 access matrix (contracts/access.yaml).
	access io.Reader
	// spec0009 is SPEC-0009's frozen contract (TASK-0080), which SPEC-0010
	// extends additively (TASK-0090).
	spec0009       baselineInputs
	spec0009Daemon io.Reader
	// spec0010 is SPEC-0010's frozen contract (TASK-0090), which SPEC-0011
	// extends additively (TASK-0103).
	spec0010       baselineInputs
	spec0010Daemon io.Reader
	// spec0011 is SPEC-0011's frozen contract (TASK-0103), which SPEC-0012
	// amends additively (TASK-0111).
	spec0011       baselineInputs
	spec0011Daemon io.Reader
	// spec0012 is SPEC-0012's frozen contract (TASK-0111), which SPEC-0013
	// amends additively (TASK-0120).
	spec0012       baselineInputs
	spec0012Daemon io.Reader
	// eggFeatures is SPEC-0013's fixed console patterns with their vectors
	// (contracts/egg/features.yaml, D10, D25(17)).
	eggFeatures io.Reader
	// spec0013 is SPEC-0013's frozen contract (TASK-0120), which SPEC-0014
	// extends additively (TASK-0128).
	spec0013       baselineInputs
	spec0013Daemon io.Reader
	// compat is the contract of the compatible API (SPEC-0016, TASK-0526).
	compat compatInputs
}

var contractFiles = []string{
	"contracts/errors.yaml", "contracts/permissions.yaml", "contracts/openapi/panel.yaml", wsSource,
	templateSource, vectorsSource,
	baselineOpenAPI, baselineErrors, baselinePermissions,
	daemonOpenAPI,
	spec0002OpenAPIFile, spec0002ErrorsFile, spec0002PermissionsFile,
	jvmSource,
	"tools/gen/breaking-spec0003/openapi/panel.yaml", "tools/gen/breaking-spec0003/errors.yaml", "tools/gen/breaking-spec0003/permissions.yaml",
	spec0004OpenAPIFile, spec0004ErrorsFile, spec0004PermissionsFile,
	spec0005OpenAPIFile, spec0005ErrorsFile, spec0005PermissionsFile,
	"contracts/backup/recovery-file.v1.schema.json", "contracts/backup/server-description.v1.schema.json",
	"contracts/backup/repository-paths.v1.yaml", "contracts/backup/recovery-kat.v1.json", "contracts/backup/schema-fixtures.v1.json",
	spec0005Baseline + "/openapi/daemon.yaml",
	spec0006OpenAPIFile, spec0006ErrorsFile, spec0006PermissionsFile,
	spec0006Baseline + "/openapi/daemon.yaml",
	spec0007OpenAPIFile, spec0007ErrorsFile, spec0007PermissionsFile,
	spec0007Baseline + "/openapi/daemon.yaml",
	"contracts/activity.yaml", "contracts/activity-fixtures.yaml", "contracts/settings.yaml",
	spec0008OpenAPIFile, spec0008ErrorsFile, spec0008PermissionsFile,
	spec0008Baseline + "/openapi/daemon.yaml",
	accessSource,
	spec0009OpenAPIFile, spec0009ErrorsFile, spec0009PermissionsFile,
	spec0009Baseline + "/openapi/daemon.yaml",
	spec0010OpenAPIFile, spec0010ErrorsFile, spec0010PermissionsFile,
	spec0010Baseline + "/openapi/daemon.yaml",
	spec0011OpenAPIFile, spec0011ErrorsFile, spec0011PermissionsFile,
	spec0011Baseline + "/openapi/daemon.yaml",
	spec0012OpenAPIFile, spec0012ErrorsFile, spec0012PermissionsFile,
	spec0012Baseline + "/openapi/daemon.yaml",
	eggFeaturesSource,
	spec0013OpenAPIFile, spec0013ErrorsFile, spec0013PermissionsFile,
	spec0013Baseline + "/openapi/daemon.yaml",
	// SPEC-0006 D116, D117 (TASK-0415): appended so earlier positions stay stable.
	"contracts/backup/panel-profile.v1.schema.json", "contracts/backup/panel-profile-content.v1.schema.json",
	// SPEC-0016 (TASK-0526): the compatible API.
	compatRoutes, compatErrors, compatPermissions, compatActivity, compatOpenAPI,
}

func newContractInputs(readers []io.Reader) contractInputs {
	return contractInputs{
		errors: readers[0], permissions: readers[1], openAPI: readers[2], ws: readers[3],
		template: readers[4], vectors: readers[5],
		baseline:       baselineInputs{openAPI: readers[6], errors: readers[7], permissions: readers[8]},
		daemonOpenAPI:  readers[9],
		spec0002:       baselineInputs{openAPI: readers[10], errors: readers[11], permissions: readers[12]},
		jvm:            readers[13],
		spec0003:       baselineInputs{openAPI: readers[14], errors: readers[15], permissions: readers[16]},
		spec0004:       baselineInputs{openAPI: readers[17], errors: readers[18], permissions: readers[19]},
		spec0005:       baselineInputs{openAPI: readers[20], errors: readers[21], permissions: readers[22]},
		backup:         [7]io.Reader{readers[23], readers[24], readers[25], readers[26], readers[27], readers[66], readers[67]},
		spec0005Daemon: readers[28],
		spec0006:       baselineInputs{openAPI: readers[29], errors: readers[30], permissions: readers[31]},
		spec0006Daemon: readers[32],
		spec0007:       baselineInputs{openAPI: readers[33], errors: readers[34], permissions: readers[35]},
		spec0007Daemon: readers[36], activity: readers[37], activityFixtures: readers[38], settings: readers[39],
		spec0008:       baselineInputs{openAPI: readers[40], errors: readers[41], permissions: readers[42]},
		spec0008Daemon: readers[43], access: readers[44],
		spec0009:       baselineInputs{openAPI: readers[45], errors: readers[46], permissions: readers[47]},
		spec0009Daemon: readers[48],
		spec0010:       baselineInputs{openAPI: readers[49], errors: readers[50], permissions: readers[51]},
		spec0010Daemon: readers[52],
		spec0011:       baselineInputs{openAPI: readers[53], errors: readers[54], permissions: readers[55]},
		spec0011Daemon: readers[56],
		spec0012:       baselineInputs{openAPI: readers[57], errors: readers[58], permissions: readers[59]},
		spec0012Daemon: readers[60],
		eggFeatures:    readers[61],
		spec0013:       baselineInputs{openAPI: readers[62], errors: readers[63], permissions: readers[64]},
		spec0013Daemon: readers[65],
		compat:         compatInputs{routes: readers[68], errors: readers[69], permissions: readers[70], activity: readers[71], openAPI: readers[72]},
	}
}

func generateCatalogs() (err error) {
	repository, err := os.OpenRoot(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, repository.Close()) }()
	readers := make([]io.Reader, len(contractFiles))
	for i, name := range contractFiles {
		file, err := repository.Open(name)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, file.Close()) }()
		readers[i] = file
	}
	root, err := repository.OpenRoot(stageName)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return writeCatalogs(root, newContractInputs(readers))
}

func keySet[T any](entries []T, key func(T) string) map[string]bool {
	set := map[string]bool{}
	for _, entry := range entries {
		set[key(entry)] = true
	}
	return set
}

func writeCatalogs(root *os.Root, in contractInputs) error {
	// Validate every input and render every output before writing staging.
	entries, err := parseErrors(in.errors)
	if err != nil {
		return err
	}
	errorCodes := keySet(entries, func(e errorEntry) string { return e.Code })
	permissionEntries, err := parsePermissions(in.permissions)
	if err != nil {
		return err
	}
	// SPEC-0010 D30: the current catalog carries § Permission implications.
	if err := checkPermissionImplications(permissionEntries); err != nil {
		return err
	}
	permissionKeys := keySet(permissionEntries, func(p permissionEntry) string { return p.Key })
	openAPIData, err := readAtMost(in.openAPI, maxOpenAPIBytes)
	if err != nil {
		return err
	}
	document, err := loadOpenAPI(openAPIData)
	if err != nil {
		return err
	}
	if err := checkProblemEnums(bytes.NewReader(openAPIData), entries); err != nil {
		return err
	}
	operations, err := validateOperations(document, errorCodes, permissionKeys)
	if err != nil {
		return err
	}
	ws, err := generateWSSchema(in.ws, errorCodes)
	if err != nil {
		return err
	}
	// SPEC-0002 D30, AC-45: everything of the M1 contract is still there.
	baseline, err := loadBaseline(in.baseline)
	if err != nil {
		return err
	}
	current := &contractState{document: document, operations: operations, errors: entries, permissions: permissionEntries}
	if err := checkAdditive(baseline, current); err != nil {
		return fmt.Errorf("contract change is not additive: %w", err)
	}
	// SPEC-0003 D36: everything of SPEC-0002's frozen contract is still there.
	frozen, err := loadBaseline(in.spec0002)
	if err != nil {
		return fmt.Errorf("SPEC-0002 baseline: %w", err)
	}
	if err := checkAdditive(frozen, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0002: %w", err)
	}
	previous, err := loadBaseline(in.spec0003)
	if err != nil {
		return fmt.Errorf("SPEC-0003 baseline: %w", err)
	}
	if err := checkAdditive(previous, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0003: %w", err)
	}
	// SPEC-0005 § Contract delta: everything of SPEC-0004's frozen contract is still there.
	resources, err := loadBaseline(in.spec0004)
	if err != nil {
		return fmt.Errorf("SPEC-0004 baseline: %w", err)
	}
	if err := checkAdditive(resources, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0004: %w", err)
	}
	core, err := loadBaseline(in.spec0005)
	if err != nil {
		return fmt.Errorf("SPEC-0005 baseline: %w", err)
	}
	if err := checkAdditive(core, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0005: %w", err)
	}
	schedules, err := loadBaseline(in.spec0006)
	if err != nil {
		return fmt.Errorf("SPEC-0006 baseline: %w", err)
	}
	if err := checkAdditive(schedules, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0006: %w", err)
	}
	frozen7, err := loadBaseline(in.spec0007)
	if err != nil {
		return fmt.Errorf("SPEC-0007 baseline: %w", err)
	}
	if err := checkAdditive(frozen7, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0007: %w", err)
	}
	frozen8, err := loadBaseline(in.spec0008)
	if err != nil {
		return fmt.Errorf("SPEC-0008 baseline: %w", err)
	}
	if err := checkAdditive(frozen8, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0008: %w", err)
	}
	frozen9, err := loadBaseline(in.spec0009)
	if err != nil {
		return fmt.Errorf("SPEC-0009 baseline: %w", err)
	}
	if err := checkAdditive(frozen9, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0009: %w", err)
	}
	frozen10, err := loadBaseline(in.spec0010)
	if err != nil {
		return fmt.Errorf("SPEC-0010 baseline: %w", err)
	}
	if err := checkAdditive(frozen10, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0010: %w", err)
	}
	frozen11, err := loadBaseline(in.spec0011)
	if err != nil {
		return fmt.Errorf("SPEC-0011 baseline: %w", err)
	}
	if err := checkAdditive(frozen11, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0011: %w", err)
	}
	frozen12, err := loadBaseline(in.spec0012)
	if err != nil {
		return fmt.Errorf("SPEC-0012 baseline: %w", err)
	}
	if err := checkAdditive(frozen12, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0012: %w", err)
	}
	frozen13, err := loadBaseline(in.spec0013)
	if err != nil {
		return fmt.Errorf("SPEC-0013 baseline: %w", err)
	}
	if err := checkAdditive(frozen13, current); err != nil {
		return fmt.Errorf("contract change is not additive to SPEC-0013: %w", err)
	}
	// SPEC-0009 D38, D63: every operation names its access-matrix route class.
	access, err := parseAccess(in.access)
	if err != nil {
		return fmt.Errorf("access matrix: %w", err)
	}
	if err := checkOperationAccess(operations, access); err != nil {
		return err
	}
	// SPEC-0010 D25, D31: dominance and per-widget permissions.
	if err := checkAdminAnnotations(operations, permissionEntries); err != nil {
		return err
	}
	// SPEC-0011 D29: every operation names its transfer conflict state.
	if err := checkTransferAnnotations(operations); err != nil {
		return err
	}
	// SPEC-0014 D70: the node maintenance refusal of client server mutations.
	if err := checkNodeMaintenance(operations); err != nil {
		return err
	}
	activityFile, err := parseActivityCatalog(in.activity)
	if err != nil {
		return fmt.Errorf("activity catalog: %w", err)
	}
	activity := activityFile.Events
	if err := checkActivityProperties(document, activity); err != nil {
		return fmt.Errorf("contracts/openapi/panel.yaml: %w", err)
	}
	activityFixtures, err := parseActivityFixtures(in.activityFixtures, activity)
	if err != nil {
		return fmt.Errorf("activity fixtures: %w", err)
	}
	settings, err := parseSettings(in.settings)
	if err != nil {
		return fmt.Errorf("settings catalog: %w", err)
	}
	backup, err := readBackupContract(in.backup)
	if err != nil {
		return fmt.Errorf("backup file contract: %w", err)
	}
	dataOperations, err := loadDaemonContract(in.daemonOpenAPI, entries, errorCodes)
	if err != nil {
		return err
	}
	previousData, err := loadDaemonContract(in.spec0005Daemon, core.errors, keySet(core.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return fmt.Errorf("SPEC-0005 daemon baseline: %w", err)
	}
	if err = checkDaemonAdditive(previousData, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0005: %w", err)
	}
	backupData, err := loadDaemonContract(in.spec0006Daemon, schedules.errors, keySet(schedules.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return fmt.Errorf("SPEC-0006 daemon baseline: %w", err)
	}
	if err := checkDaemonAdditive(backupData, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0006: %w", err)
	}
	frozen7Data, err := loadDaemonContract(in.spec0007Daemon, frozen7.errors, keySet(frozen7.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen7Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0007: %w", err)
	}
	frozen8Data, err := loadDaemonContract(in.spec0008Daemon, frozen8.errors, keySet(frozen8.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen8Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0008: %w", err)
	}
	frozen9Data, err := loadDaemonContract(in.spec0009Daemon, frozen9.errors, keySet(frozen9.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen9Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0009: %w", err)
	}
	frozen10Data, err := loadDaemonContract(in.spec0010Daemon, frozen10.errors, keySet(frozen10.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen10Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0010: %w", err)
	}
	frozen11Data, err := loadDaemonContract(in.spec0011Daemon, frozen11.errors, keySet(frozen11.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen11Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0011: %w", err)
	}
	frozen12Data, err := loadDaemonContract(in.spec0012Daemon, frozen12.errors, keySet(frozen12.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen12Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0012: %w", err)
	}
	frozen13Data, err := loadDaemonContract(in.spec0013Daemon, frozen13.errors, keySet(frozen13.errors, func(e errorEntry) string { return e.Code }))
	if err != nil {
		return err
	}
	if err := checkDaemonAdditive(frozen13Data, dataOperations); err != nil {
		return fmt.Errorf("daemon contract is not additive to SPEC-0013: %w", err)
	}
	compat, err := parseCompat(in.compat, compatNative{entries, permissionEntries, operations, dataOperations, activity})
	if err != nil {
		return err
	}
	egg, err := readEggContract(in.template, in.vectors)
	if err != nil {
		return err
	}
	jvm, err := parseJVMContract(in.jvm)
	if err != nil {
		return fmt.Errorf("%s: %w", jvmSource, err)
	}
	if err := checkJVMProfileIDs(document, jvm); err != nil {
		return err
	}
	// SPEC-0013 D10, D25(17): fixed patterns for every EggFeature id,
	// validated against their vectors.
	featureIDs, err := eggFeatureIDs(document)
	if err != nil {
		return err
	}
	features, err := parseFeatureContract(in.eggFeatures, featureIDs)
	if err != nil {
		return fmt.Errorf("%s: %w", eggFeaturesSource, err)
	}

	outputs := []struct {
		path   string
		render func() ([]byte, error)
	}{
		{"activity/catalog.go", func() ([]byte, error) { return renderActivityGo(activity, activityFile.NotRecorded) }},
		{"activity/recorder.go", renderActivityRecorderGo},
		{"settings/catalog.go", func() ([]byte, error) { return renderSettingsGo(settings) }},
		{"web/api-client/src/activity.ts", func() ([]byte, error) { return renderActivityTS(activity, activityFixtures), nil }},
		{"web/api-client/src/settings.ts", func() ([]byte, error) { return renderSettingsTS(settings), nil }},
		{"backup/files.go", func() ([]byte, error) { return renderBackupGo(backup) }},
		{"web/api-client/src/backup.ts", func() ([]byte, error) { return renderBackupTS(backup), nil }},
		{"errors/errors.go", func() ([]byte, error) { return renderErrors(entries) }},
		{"errors/operations.go", func() ([]byte, error) { return renderErrorTable(operations) }},
		{"permissions/permissions.go", func() ([]byte, error) { return renderPermissions(permissionEntries) }},
		{"permissions/operations.go", func() ([]byte, error) { return renderPermissionTable(operations) }},
		{"permissions/access.go", func() ([]byte, error) { return renderAccessGo(access, operations) }},
		{"permissions/admin.go", func() ([]byte, error) { return renderAdminGo(operations) }},
		{"permissions/transfer.go", func() ([]byte, error) { return renderTransferGo(operations) }},
		{"permissions/maintenance.go", func() ([]byte, error) { return renderNodeMaintenanceGo(operations) }},
		{"ws/console.go", func() ([]byte, error) { return renderWSGo(ws) }},
		{"web/ws-types/src/index.ts", func() ([]byte, error) { return renderWSTS(ws), nil }},
		{"web/permissions/src/index.ts", func() ([]byte, error) {
			return append(renderPermissionsTS(permissionEntries, operations), renderAccessTS(access, operations)...), nil
		}},
		{"web/api-client/src/errors.ts", func() ([]byte, error) { return renderErrorsTS(entries, operations), nil }},
		{"egg/egg.go", func() ([]byte, error) { return renderEggGo(egg) }},
		{"egg/jvm.go", func() ([]byte, error) { return renderJVMGo(jvm) }},
		{"egg/features.go", func() ([]byte, error) { return renderFeaturesGo(features) }},
		{"egg/" + eggSchemaFile, func() ([]byte, error) { return renderEggSchema(document) }},
		{"web/api-client/src/egg.ts", func() ([]byte, error) { return append(renderEggTS(egg), renderJVMTS(jvm)...), nil }},
		{"datapath/endpoints.go", func() ([]byte, error) { return renderDatapath(dataOperations) }},
		{"compat/compat.go", renderCompatRuntime},
		{"compat/types.go", func() ([]byte, error) { return renderCompatTypes(compat) }},
		{"compat/routes.go", func() ([]byte, error) { return renderCompatRoutes(compat) }},
		{"compat/errors.go", func() ([]byte, error) { return renderCompatErrors(compat) }},
		{"compat/permissions.go", func() ([]byte, error) { return renderCompatPermissions(compat) }},
		{"compat/activity.go", func() ([]byte, error) { return renderCompatActivity(compat) }},
	}
	rendered := make([][]byte, len(outputs))
	for i, output := range outputs {
		if rendered[i], err = output.render(); err != nil {
			return fmt.Errorf("render %s: %w", output.path, err)
		}
	}
	for i, output := range outputs {
		if err := writeStaged(root, output.path, rendered[i]); err != nil {
			return err
		}
	}
	return nil
}
