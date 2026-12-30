package http

import (
	"encoding/json"
	"net/http"
	"strconv"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// SPEC-0004 server resources in the API (TASK-0033).

// zeroHash is the config_hash of an AppliedResources the daemon has not
// reported yet (Server.applied_resources is always present, D74).
const zeroHash = "0000000000000000000000000000000000000000000000000000000000000000"

func intsOf(v []uint32) []int {
	out := make([]int, 0, len(v))
	for _, x := range v {
		out = append(out, int(x))
	}
	return out
}

func appliedJSON(s servers.Server) *openapi.AppliedResources {
	a := s.Applied
	out := &openapi.AppliedResources{
		CpuMode: openapi.CpuMode(s.CPU.Mode), Cpuset: []int{}, UnlimitedCpu: s.Limits.UnlimitedCPU,
		UnlimitedDisk: s.Limits.UnlimitedDisk, DiskQuotaMode: openapi.DiskQuotaModeMeasured, ConfigHash: zeroHash,
		ReportedAt: s.CreatedAt.UTC(),
	}
	if s.Extra != nil && s.Extra.NodeDiskQuotaMode != "" {
		out.DiskQuotaMode = openapi.DiskQuotaMode(s.Extra.NodeDiskQuotaMode)
	}
	if a == nil {
		return out
	}
	out.UnlimitedCpu, out.UnlimitedDisk, out.UpdateOpen = a.UnlimitedCPU, a.UnlimitedDisk, a.UpdateOpen
	if a.CPUMode != "" {
		out.CpuMode = openapi.CpuMode(a.CPUMode)
	}
	if a.DiskQuotaMode != "" {
		out.DiskQuotaMode = openapi.DiskQuotaMode(a.DiskQuotaMode)
	}
	if a.ConfigHash != "" {
		out.ConfigHash = a.ConfigHash
	}
	out.QuotaGeneration, out.CpuGeneration, out.MemoryGeneration = int(a.QuotaGeneration), int(a.CPUGeneration), int(a.MemoryGeneration) //nolint:gosec // generations
	out.ReportedAt = a.ReportedAt.UTC()
	if !a.UnlimitedDisk {
		d := int(a.DiskBytes >> 20)
		out.DiskMib = &d
	}
	if a.MigrationPhase != "" {
		p := openapi.MigrationPhase(a.MigrationPhase)
		out.MigrationPhase = &p
	}
	if a.ContainerRunning && a.ContainerID != "" && a.ContainerStartedAt != nil {
		out.Container = &openapi.AppliedContainer{Id: a.ContainerID, StartedAt: a.ContainerStartedAt.UTC()}
		m := int(a.MemoryBytes >> 20)
		out.MemoryMib = &m
		if !a.UnlimitedCPU && a.CPUPercent >= servers.MinCPU {
			c := int(a.CPUPercent)
			out.CpuPercent = &c
		}
		out.Cpuset = intsOf(a.Cpuset)
	}
	return out
}

// MigrationJSON renders a MigrationStatus.
func MigrationJSON(m infra.Migration) openapi.MigrationStatus {
	out := openapi.MigrationStatus{ServerId: m.ServerID, Phase: openapi.MigrationPhase(m.Phase), ProgressPermille: m.ProgressPermille,
		BytesDone: int(m.BytesDone), UpdatedAt: m.UpdatedAt.UTC(), ErrorType: servers.ErrorType(m.ErrorCode)} //nolint:gosec // bounded
	if m.BytesTotal != nil {
		t := int(*m.BytesTotal) //nolint:gosec // bounded
		out.BytesTotal = &t
	}
	return out
}

// addResources fills the SPEC-0004 properties of a Server (always sent
// after TASK-0033). Hidden variable values are never part of them: the
// effective command line is stored as the daemon redacted it (S-13).
func addResources(out *openapi.Server, s servers.Server) {
	out.BackupLimit = &s.BackupLimit
	out.DatabaseLimit = &s.DatabaseLimit
	out.ScheduleCount = &s.ScheduleCount
	out.RestoreResult = s.RestoreResult.JSON()
	if s.RestoreState != nil {
		state := openapi.ServerRestoreState(*s.RestoreState)
		out.RestoreState = &state
	}
	if len(s.RestoreProgress) > 0 {
		_ = json.Unmarshal(s.RestoreProgress, &out.RestoreProgress)
	}
	gen := int(s.ConfigGeneration)
	out.Generation = &gen
	unl := openapi.ServerUnlimited{Disk: s.Limits.UnlimitedDisk, Cpu: s.Limits.UnlimitedCPU}
	out.Limits.Unlimited = &unl
	if p := int(s.Limits.Pids); p != 0 {
		out.Limits.Pids = &p
	}
	rr := s.RestartRequired
	out.RestartRequired = &rr
	fields := make([]openapi.ServerRestartRequiredFields, 0, len(s.RestartRequiredFields))
	for _, f := range s.RestartRequiredFields {
		fields = append(fields, openapi.ServerRestartRequiredFields(f))
	}
	out.RestartRequiredFields = &fields
	qr := s.QuotaRepairPending
	out.QuotaRepairPending = &qr
	out.AppliedResources = appliedJSON(s)
	if m := s.StorageMigration; m != nil {
		mj := MigrationJSON(*m)
		out.StorageMigration = &mj
	}
	cpu := openapi.ServerCpu{Mode: openapi.CpuMode(s.CPU.Mode), CoreIndexes: []int{}}
	if s.CPU.DedicatedCores != nil {
		n := int(*s.CPU.DedicatedCores)
		cpu.DedicatedCores = &n
	}
	bridge := servers.BridgeAddress(s)
	out.BridgeAddress = &bridge
	if x := s.Extra; x != nil {
		heap := int(x.HeapMiB)
		out.HeapMib = &heap
		cpu.CoreIndexes = append(cpu.CoreIndexes, x.CoreIndexes...)
		if u := x.PendingUpdate; u != nil {
			// SPEC-0004 D87: a late success that no longer fits the node
			// shows as drift with the admission error; a new update resolves
			// it.
			state := openapi.PendingResourceUpdateState(u.State)
			p := &openapi.PendingResourceUpdate{CommandId: u.CommandID, State: state,
				ErrorType: servers.ErrorType(u.ErrorCode), RequestedAt: u.RequestedAt.UTC()}
			if u.FinishedAt != nil {
				t := u.FinishedAt.UTC()
				p.FinishedAt = &t
			}
			out.PendingResourceUpdate = p
		}
		if x.Sample != nil {
			var r openapi.ServerResources
			if json.Unmarshal(x.Sample, &r) == nil {
				out.Resources = &r
			}
		}
	}
	out.Cpu = &cpu
	if e := s.LastExit; e != nil {
		ex := &openapi.ServerExit{Reason: openapi.ServerExitReason(e.Reason), OccurredAt: e.OccurredAt.UTC()}
		if e.ExitCode != nil {
			c := int(*e.ExitCode)
			ex.ExitCode = &c
		}
		out.LastExit = ex
	}
	if len(s.EffectiveStartup) > 0 {
		var es openapi.EffectiveStartup
		if json.Unmarshal(s.EffectiveStartup, &es) == nil {
			out.EffectiveStartup = &es
		}
	}
}

// JVMJSON renders ServerJvmSettings.
func JVMJSON(j servers.JVMSettings) openapi.ServerJvmSettings {
	out := openapi.ServerJvmSettings{Mode: openapi.ServerJvmSettingsMode(j.Mode), ExtraFlags: append([]string{}, j.ExtraFlags...)}
	if j.Profile != nil {
		p := openapi.JvmProfileID(*j.Profile)
		out.Profile = &p
	}
	return out
}

func parseUnlimited(f *jsonbody.Fields, limits jsonbody.Object) (disk, cpu bool) {
	if _, present := limits["unlimited"]; !present {
		return false, false
	}
	u, ok := f.Object("/limits", limits, "unlimited")
	if !ok {
		return false, false
	}
	f.Only("/limits/unlimited", u, "disk", "cpu")
	return boolMember(f, "/limits/unlimited", u, "disk"), boolMember(f, "/limits/unlimited", u, "cpu")
}

// boolMember reads a required boolean member.
func boolMember(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string) bool {
	b, ok := obj[name].(bool)
	if !ok {
		f.Add(jsonbody.Pointer(prefix, name), apierrors.ValidationFailed)
	}
	return b
}

// parseLimits reads a ServerLimits object (cpu_percent up to 6400, D53).
// swap and pids are nil when absent, as that means the default on create and
// the current value on update (TASK-0534).
func parseLimits(f *jsonbody.Fields, limits jsonbody.Object) (l servers.Limits, swap, pids *int32) {
	f.Only("/limits", limits, "memory_mib", "cpu_percent", "disk_mib", "unlimited", "swap_mib", "pids")
	m, _ := f.Int("/limits", limits, "memory_mib", servers.MinMemoryMiB, servers.MaxMemoryMiB)
	c, _ := f.Int("/limits", limits, "cpu_percent", servers.MinCPU, servers.MaxCPU)
	d, _ := f.Int("/limits", limits, "disk_mib", servers.MinDiskMiB, servers.MaxDiskMiB)
	l = servers.Limits{MemoryMiB: int32(m), CPUPercent: int32(c), DiskMiB: int32(d)} //nolint:gosec // range-checked
	l.UnlimitedDisk, l.UnlimitedCPU = parseUnlimited(f, limits)
	return l, optInt(f, "/limits", limits, "swap_mib", servers.UnlimitedSwap, servers.MaxSwapMiB),
		optInt(f, "/limits", limits, "pids", 1, servers.MaxPids)
}

// optInt reads an integer member that may be absent (nil), but not null.
func optInt(f *jsonbody.Fields, prefix string, obj jsonbody.Object, name string, lo, hi int64) *int32 {
	if _, present := obj[name]; !present {
		return nil
	}
	n, ok := f.Int(prefix, obj, name, lo, hi)
	if !ok {
		return nil
	}
	return new(int32(n)) //nolint:gosec // range-checked
}

// parseContainerSettings reads a ServerContainerSettings object.
func parseContainerSettings(f *jsonbody.Fields, obj jsonbody.Object) *servers.ContainerSettings {
	const prefix = "/container_settings"
	o, ok := f.Object("", obj, "container_settings")
	if !ok {
		return nil
	}
	f.Only(prefix, o, "docker_labels", "tmpfs_size_mib", "tmpfs_exec")
	out := &servers.ContainerSettings{TmpfsSizeMiB: optInt(f, prefix, o, "tmpfs_size_mib", 1, servers.MaxTmpfsMiB)}
	if _, present := o["tmpfs_exec"]; present {
		out.TmpfsExec = new(boolMember(f, prefix, o, "tmpfs_exec"))
	}
	v, present := o["docker_labels"]
	if !present {
		return out
	}
	list, ok := v.([]any)
	if !ok || len(list) > servers.MaxDockerLabels {
		f.Add(prefix+"/docker_labels", apierrors.ValidationFailed)
		return out
	}
	out.DockerLabels = make([]servers.DockerLabel, 0, len(list))
	seen := make(map[string]bool, len(list))
	for i, e := range list {
		p := prefix + "/docker_labels/" + strconv.Itoa(i)
		l, ok := e.(jsonbody.Object)
		if !ok {
			f.Add(p, apierrors.ValidationFailed)
			continue
		}
		f.Only(p, l, "key", "value")
		key, keyOK := f.String(p, l, "key", true)
		if keyOK && (!servers.ValidDockerLabelKey(key) || seen[key]) {
			f.Add(p+"/key", apierrors.ValidationFailed)
		}
		seen[key] = true
		value, valueOK := f.String(p, l, "value", true)
		if valueOK && !servers.ValidDockerLabelValue(value) {
			f.Add(p+"/value", apierrors.ValidationFailed)
		}
		out.DockerLabels = append(out.DockerLabels, servers.DockerLabel{Key: key, Value: value})
	}
	return out
}

// containerJSON renders ServerContainerSettings.
func containerJSON(c servers.ContainerSettings) openapi.ServerContainerSettings {
	out := openapi.ServerContainerSettings{TmpfsExec: c.TmpfsExec}
	if c.TmpfsSizeMiB != nil {
		out.TmpfsSizeMib = new(int(*c.TmpfsSizeMiB))
	}
	if c.DockerLabels != nil {
		labels := make([]struct {
			Key   string `json:"key"`
			Value string `json:"value"`
		}, 0, len(c.DockerLabels))
		for _, l := range c.DockerLabels {
			labels = append(labels, l)
		}
		out.DockerLabels = &labels
	}
	return out
}

// parseCPU reads a ServerCpuRequest.
func parseCPU(f *jsonbody.Fields, obj jsonbody.Object) servers.CPU {
	o, ok := f.Object("", obj, "cpu")
	if !ok {
		return servers.CPU{Mode: servers.CPUShared}
	}
	f.Only("/cpu", o, "mode", "dedicated_cores")
	mode, ok := f.String("/cpu", o, "mode", true)
	if ok && mode != servers.CPUShared && mode != servers.CPUDedicated {
		f.Add("/cpu/mode", apierrors.ValidationFailed)
	}
	out := servers.CPU{Mode: mode}
	v, present := o["dedicated_cores"]
	switch {
	case !present:
		f.Add("/cpu/dedicated_cores", apierrors.ValidationFailed)
	case v != nil:
		if n, ok := f.Int("/cpu", o, "dedicated_cores", 1, servers.MaxDedicated); ok {
			c := int32(n) //nolint:gosec // range-checked
			out.DedicatedCores = &c
		}
	}
	return out
}

// parseJVM reads a ServerJvmSettings; the extra flags' schema bounds are
// checked here, the D23 rules by the planner.
func parseJVM(f *jsonbody.Fields, obj jsonbody.Object) servers.JVMSettings {
	o, ok := f.Object("", obj, "jvm")
	if !ok {
		return servers.DefaultJVM()
	}
	f.Only("/jvm", o, "mode", "profile", "extra_flags")
	out := servers.JVMSettings{ExtraFlags: []string{}}
	if mode, ok := f.String("/jvm", o, "mode", true); ok {
		if mode != servers.JVMAuto && mode != servers.JVMProfile && mode != servers.JVMOff {
			f.Add("/jvm/mode", apierrors.ValidationFailed)
		}
		out.Mode = mode
	}
	if v, present := o["profile"]; !present {
		f.Add("/jvm/profile", apierrors.ValidationFailed)
	} else if v != nil {
		if p, ok := f.String("/jvm", o, "profile", true); ok {
			switch openapi.JvmProfileID(p) {
			case openapi.JvmProfileIDG1Aikar, openapi.JvmProfileIDG1AikarLarge, openapi.JvmProfileIDZgc:
			default:
				f.Add("/jvm/profile", apierrors.ValidationFailed)
			}
			out.Profile = &p
		}
	}
	list, ok := o["extra_flags"].([]any)
	if !ok || len(list) > 32 {
		f.Add("/jvm/extra_flags", apierrors.ValidationFailed)
		return out
	}
	for i, e := range list {
		s, ok := e.(string)
		if !ok || len(s) < 2 || len(s) > 256 {
			f.Add("/jvm/extra_flags/"+strconv.Itoa(i), apierrors.ValidationFailed)
			continue
		}
		out.ExtraFlags = append(out.ExtraFlags, s)
	}
	return out
}

// ParseResourcesUpdate reads a ServerResourcesUpdate strictly: every member
// is required but io_weight and container_settings, at least one part is
// non-null.
func ParseResourcesUpdate(obj jsonbody.Object) (servers.UpdateInput, error) {
	var in servers.UpdateInput
	var f jsonbody.Fields
	f.Only("", obj, "expected_generation", "limits", "cpu", "jvm", "confirm_unlimited_cpu_contention", "io_weight", "container_settings")
	g, _ := f.Int("", obj, "expected_generation", 1, 1<<53-1)
	in.ExpectedGeneration = g
	for _, k := range []string{"limits", "cpu", "jvm", "confirm_unlimited_cpu_contention"} {
		if _, ok := obj[k]; !ok {
			f.Add("/"+k, apierrors.ValidationFailed)
		}
	}
	if obj["limits"] != nil {
		if limits, ok := f.Object("", obj, "limits"); ok {
			l, swap, pids := parseLimits(&f, limits)
			in.Limits, in.SwapMiB, in.Pids = &l, swap, pids
		}
	}
	if obj["cpu"] != nil {
		c := parseCPU(&f, obj)
		in.CPU = &c
	}
	if obj["jvm"] != nil {
		j := parseJVM(&f, obj)
		in.JVM = &j
	}
	if _, ok := obj["confirm_unlimited_cpu_contention"]; ok {
		in.Confirm = boolMember(&f, "", obj, "confirm_unlimited_cpu_contention")
	}
	// SPEC-0014 D23, D49 (TASK-0136): absent or null keeps the IO weight.
	if v, present := obj["io_weight"]; present && v != nil {
		if n, ok := f.Int("", obj, "io_weight", servers.MinIOWeight, servers.MaxIOWeight); ok {
			w := int32(n) //nolint:gosec // range-checked
			in.IOWeight = &w
		}
	}
	// TASK-0534: absent keeps the overrides, an object replaces all of them.
	if _, present := obj["container_settings"]; present {
		in.Container = parseContainerSettings(&f, obj)
	}
	if obj["limits"] == nil && obj["cpu"] == nil && obj["jvm"] == nil && obj["io_weight"] == nil && obj["container_settings"] == nil {
		f.Add("", apierrors.ValidationFailed)
	}
	return in, f.Err()
}

// UpdateServerResources implements PATCH
// /api/application/servers/{server_id}/resources (admin.servers.resources;
// an unlimited flag set or changed also needs admin.servers.unlimited,
// checked by the service before the values are used).
func (h *Handlers) UpdateServerResources(w http.ResponseWriter, r *http.Request, serverID openapi.ServerID) {
	subj := authz.SubjectFrom(r.Context())
	if !h.adminFirst(w, r, permissions.AdminServersResources) {
		return
	}
	obj, err := jsonbody.Read(r)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	in, err := ParseResourcesUpdate(obj)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	cmdID, err := h.svc.UpdateResources(r.Context(), subj, serverID, in)
	if err != nil {
		problem.Write(w, r, h.logger, err)
		return
	}
	jsonbody.Write(w, http.StatusAccepted, openapi.ResourceUpdateAccepted{CommandId: cmdID})
}
