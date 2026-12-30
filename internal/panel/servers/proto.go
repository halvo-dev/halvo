package servers

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/servers/store"
)

// NodeLink forms of the SPEC-0004 resource model (§ Contract delta → NodeLink).

func protoLimits(l Limits) *daemonv1.ServerLimits {
	return &daemonv1.ServerLimits{
		MemoryBytes:   uint64(l.MemoryMiB) * mib, //nolint:gosec // 128..1048576 (check constraint)
		CpuPercent:    uint32(l.CPUPercent),      //nolint:gosec // 10..6400
		DiskBytes:     uint64(l.DiskMiB) * mib,   //nolint:gosec // 256..1048576
		SwapMib:       l.SwapMiB,
		Pids:          uint32(l.Pids), //nolint:gosec // 0 (the node default) or 1..32768
		UnlimitedDisk: l.UnlimitedDisk,
		UnlimitedCpu:  l.UnlimitedCPU,
	}
}

func protoCPUMode(m string) daemonv1.CpuMode {
	if m == CPUDedicated {
		return daemonv1.CpuMode_CPU_MODE_DEDICATED
	}
	return daemonv1.CpuMode_CPU_MODE_SHARED
}

func protoJVM(j JVMSettings, def format.Definition, imageLabel string) *daemonv1.JvmSettings {
	if !def.JVM() {
		return nil
	}
	out := &daemonv1.JvmSettings{ExtraFlags: slices.Clone(j.ExtraFlags)}
	if out.ExtraFlags == nil {
		out.ExtraFlags = []string{}
	}
	switch j.Mode {
	case JVMProfile:
		out.Mode = daemonv1.JvmMode_JVM_MODE_PROFILE
	case JVMOff:
		out.Mode = daemonv1.JvmMode_JVM_MODE_OFF
	default:
		out.Mode = daemonv1.JvmMode_JVM_MODE_AUTO
	}
	if j.Profile != nil {
		out.Profile = *j.Profile
	}
	if jm := imageOf(def, imageLabel).JavaMajor; jm != nil {
		out.JavaMajor = uint32(*jm) //nolint:gosec // 8..99
	}
	return out
}

// placement is the CpuPlacement of a server: dedicated_cpus are the logical
// CPUs of its committed dedicated cores from the node's latest topology; a
// core index the topology no longer has yields an empty list (the daemon
// then refuses the start, § Behavior 8.5).
func placement(cpu CPU, cores []int, r infra.Resources) *daemonv1.CpuPlacement {
	p := &daemonv1.CpuPlacement{Mode: protoCPUMode(cpu.Mode), DedicatedCpus: []uint32{}}
	if cpu.Mode != CPUDedicated {
		return p
	}
	var cpus []uint32
	for _, idx := range cores {
		c, ok := r.Core(idx)
		if !ok {
			return p
		}
		for _, l := range c.LogicalCPUs {
			cpus = append(cpus, uint32(l)) //nolint:gosec // validated ≥ 0
		}
	}
	if cpu.DedicatedCores == nil || len(cores) != int(*cpu.DedicatedCores) {
		return p // the allocation is stale
	}
	slices.Sort(cpus)
	p.DedicatedCpus = cpus
	return p
}

// ProtoSettings is the NodeSettings message (D48).
func ProtoSettings(st infra.Settings) *daemonv1.NodeSettings {
	return &daemonv1.NodeSettings{
		BackupUploadLimitKib:        uint32(st.BackupUploadLimitKiB),        //nolint:gosec // validated 0..10000000
		BackupDownloadLimitKib:      uint32(st.BackupDownloadLimitKiB),      //nolint:gosec // validated 0..10000000
		BackupLocalMaxBytes:         uint64(st.BackupLocalMaxBytes),         //nolint:gosec // validated nonnegative
		DiskOverallocationPercent:   uint32(st.DiskOverallocationPercent),   //nolint:gosec // 0..1000
		MemoryOverallocationPercent: uint32(st.MemoryOverallocationPercent), //nolint:gosec // 0..1000
		ReservedSharedCores:         uint32(st.ReservedSharedCores),         //nolint:gosec // 1..256
		MemoryReserveMib:            uint32(st.MemoryReserveMiB),            //nolint:gosec // 512..
	}
}

// committedCoreIndexes reads the committed dedicated cores of a server in
// tx (desired rows not added by a pending update, the lowest N).
func committedCoreIndexes(ctx context.Context, tx pgx.Tx, srv Server) ([]int, error) {
	if srv.CPU.Mode != CPUDedicated {
		return nil, nil
	}
	rows, err := store.New(tx).ServerCores(ctx, srv.ID)
	if err != nil {
		return nil, dbErr("server cores", err)
	}
	var out []int
	for _, c := range rows {
		if c.Desired && c.PendingCommandID == nil {
			out = append(out, int(c.CoreIndex))
		}
	}
	return committedCores(out, srv.CPU), nil
}

// addResources completes a ServerSpec with the SPEC-0004 fields (§ Contract
// delta rules: runtime always set, jvm iff runtime = JVM).
func addResources(spec *daemonv1.ServerSpec, srv Server, def format.Definition, cores []int, r infra.Resources) {
	spec.Limits = protoLimits(srv.Limits)
	spec.Runtime = daemonv1.EggRuntime_EGG_RUNTIME_NONE
	if def.JVM() {
		spec.Runtime = daemonv1.EggRuntime_EGG_RUNTIME_JVM
	}
	spec.Cpu = placement(srv.CPU, cores, r)
	spec.Jvm = protoJVM(srv.JVM, def, srv.ImageLabel)
	srv.Container.addTo(spec)
}

// updateMessage builds the UpdateResources command of a resource update.
func (s *Service) updateMessage(ctx context.Context, u store.GetResourceUpdateRow) (*daemonv1.UpdateResources, error) {
	node, err := s.Infra.GetNode(ctx, s.Pool, u.NodeID)
	if err != nil {
		return nil, err
	}
	r, err := s.Infra.NodeResources(ctx, s.Pool, u.NodeID)
	if err != nil {
		return nil, err
	}
	srv, err := s.load(ctx, s.Pool, u.ServerID)
	if err != nil {
		return nil, err
	}
	def := format.TestServer()
	if e, err := s.Eggs.Load(ctx, s.Pool, srv.EggID); err == nil {
		def = e.Definition
	}
	nu := updateServer(srv, u)
	var cores []int
	if nu.CPU.Mode == CPUDedicated {
		rows, err := store.New(s.Pool).ServerCores(ctx, srv.ID)
		if err != nil {
			return nil, dbErr("server cores", err)
		}
		for _, c := range rows {
			if c.Desired {
				cores = append(cores, int(c.CoreIndex))
			}
		}
		cores = committedCores(cores, nu.CPU)
	}
	settings := ProtoSettings(r.Settings)
	if s.NodeSettingsSnapshot != nil {
		settings, err = s.NodeSettingsSnapshot(ctx, u.NodeID, node.Epoch)
		if err != nil {
			return nil, err
		}
	}
	return &daemonv1.UpdateResources{
		ServerId: u.ServerID, BaseGeneration: uint64(u.BaseGeneration), NewGeneration: uint64(u.NewGeneration), //nolint:gosec // ≥ 1
		Limits: protoLimits(nu.Limits), Cpu: placement(nu.CPU, cores, r), Jvm: protoJVM(nu.JVM, def, srv.ImageLabel),
		NodeSettings: settings,
	}, nil
}

// updateServer is srv with the values of the update u.
func updateServer(srv Server, u store.GetResourceUpdateRow) Server {
	srv.Limits = Limits{MemoryMiB: u.MemoryMib, CPUPercent: u.CpuPercent, DiskMiB: u.DiskMib, UnlimitedDisk: u.UnlimitedDisk, UnlimitedCPU: u.UnlimitedCpu,
		SwapMiB: srv.Limits.SwapMiB, Pids: srv.Limits.Pids}
	// NULL (also of an update from before TASK-0534) keeps the value.
	if u.SwapMib != nil {
		srv.Limits.SwapMiB = *u.SwapMib
	}
	if u.Pids != nil {
		srv.Limits.Pids = *u.Pids
	}
	if len(u.ContainerSettings) > 0 {
		srv.Container = parseContainerSettings(u.ContainerSettings)
	}
	srv.CPU = CPU{Mode: u.CpuMode, DedicatedCores: u.DedicatedCores}
	srv.JVM = JVMSettings{Mode: u.JvmMode, Profile: u.JvmProfile, ExtraFlags: parseFlags(u.JvmExtraFlags)}
	return srv
}
