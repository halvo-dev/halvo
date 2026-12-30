// Package config owns all halvod flag names and defaults.
package config

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/daemon/image"
	"github.com/halvo/halvo/internal/daemon/mounts"
	"github.com/halvo/halvo/internal/daemon/network"
	"github.com/halvo/halvo/internal/daemon/network/macvlan"
	"github.com/halvo/halvo/internal/shared/acmecert"
	"github.com/halvo/halvo/internal/shared/safehttp"
	"github.com/halvo/halvo/internal/shared/secret"
	"github.com/halvo/halvo/internal/shared/units"
)

// SFTP listener defaults (SPEC-0003 § Setup): all interfaces in production,
// loopback in --dev.
const (
	SftpListen    = ":2022"
	DevSftpListen = "127.0.0.1:2022"
)

type Config struct {
	ResticPath, BackupsDir string
	Command                string
	Dev                    bool
	Force                  bool
	StateDir               string
	Panel                  string
	Token                  secret.Secret
	// Fingerprint pins the panel's certificate (enroll --fingerprint,
	// TASK-0186): the SHA-256 of its DER form; nil without a pin.
	Fingerprint []byte
	Listen      string
	// SftpListen is the SFTP listener (SPEC-0003 § 5.1); "" disables SFTP.
	SftpListen string
	TLSCert    string
	TLSKey     string
	UID        uint
	GID        uint
	Images     []string
	// ImagePrefixes are the pull prefixes of the trusted image set (D46).
	ImagePrefixes []string
	LogMaxSize    string
	LogMaxFile    int
	LogBytes      uint64
	DiskReserve   uint64
	// DockerRootDir overrides the disk admission probe path (D21). Dev only:
	// for hosts where Docker runs in a VM and its root is not a host path.
	DockerRootDir string

	// TLSACMEDomain is --tls-acme-domain (SPEC-0012 D52): the data-path
	// certificate comes from an ACME CA for exactly this name. It excludes
	// --tls-cert/--tls-key; TLSACMEDir is its cache (DefaultACMEDir).
	TLSACMEDomain string
	TLSACMEDir    string
	// TLSACMEChallenge is --tls-acme-challenge (SPEC-0017 D12). With a
	// domain, Parse resolves "auto": ChallengeTLSALPN01 (answered on the
	// --listen port, which must be 443) or ChallengeHTTP01 (answered on
	// TLSACMEHTTPListen, --tls-acme-http-listen, only during an order).
	TLSACMEChallenge  string
	TLSACMEHTTPListen string

	// SPEC-0002 § CLI.
	VolumeDir          string
	ServersDir         string
	InstallLogDir      string
	ImageMaxCompressed uint64
	BridgeIPv4         netip.Prefix
	BridgeIPv6         netip.Prefix
	InstallerMemory    uint64
	// InstallerScratch is --installer-scratch (D69): what an installer with a
	// writable root filesystem may write outside the server's directory.
	InstallerScratch uint64
	UsernsRemapUser  string
	// DockerMode and DockerHost are --docker-mode and --docker-host (SPEC-0017
	// D15): with DockerRootless, Docker runs as an unprivileged user behind
	// DockerHost.
	DockerMode string
	DockerHost string
	// MountRoots are the --mount-root directories admin mounts may come
	// from (SPEC-0011 D16, D33); none = no mounts.
	MountRoots []string
	// MountOwners are the --mount-owner-uid values: besides root, the
	// UIDs that may own directories from a root to a source (D33).
	MountOwners []uint32
	// MountStagingDir holds the staging mounts (D31); default
	// /run/halvo/mounts (tmpfs, outside the data tree, cleared at boot).
	MountStagingDir string
	// DataMountTargets is --allow-data-mount-targets (SPEC-0017 D6): the
	// operator accepts mount targets below the data directory of a server.
	// Local only; the panel reads it and cannot set it (T-P04, T-C12).
	DataMountTargets bool
	// RegistryAuth is the node's registry credentials of
	// --registry-auth-file or the registry-auth credential (SPEC-0014 D53);
	// nil pulls anonymously. Loaded for run and doctor.
	RegistryAuth *image.Auth
	// MacvlanParent is --macvlan-parent (SPEC-0013 D1): the interface
	// halvo-macvlan sits on; empty (default) disables macvlan, whatever
	// the panel sends (T-P04).
	MacvlanParent string
	// AllowHostNetwork is --allow-host-network (SPEC-0017 D3): the operator
	// accepts servers in the network of the host. CustomNetworks are the
	// --custom-network names (D4), the Docker networks a server may join. Both
	// are local only; the panel reads them and cannot set them (T-P04).
	AllowHostNetwork bool
	CustomNetworks   []string

	// SPEC-0004 § CLI. VolumeDir above is deprecated: it is only the source
	// of the automatic loop-volume migration (D47).
	ProjectFirstID, ProjectLastID uint32
	DiskCheckInterval             time.Duration
	CPUBurst                      bool
	RepairMaxEntries              int64
	RepairMaxDuration             time.Duration

	// halvod doctor (§ 13); Quick is SPEC-0012 D16's `doctor --quick`.
	JSON  bool
	Probe bool
	Quick bool

	// SPEC-0012 D15, D16, D23, D45(2): the daemon's own release source
	// (never from the panel), the root-only update directory, `halvod
	// uninstall --purge` and the run of `halvod update apply`.
	ReleaseURL string
	UpdateDir  string
	// SelfUpdateDisabled is --self-update disabled (TASK-0317): the node
	// neither pre-stages releases nor accepts UpdateDaemon. Always true with
	// ImageMode.
	SelfUpdateDisabled bool
	// ImageMode is HALVOD_DEPLOYMENT=image: halvod runs in its Docker image
	// (SPEC-0017 D14), not as the host's service.
	ImageMode bool
	// TestHost is HALVOD_DEPLOYMENT=test-host: the container halvod runs in
	// stands for the host of the service, in tests only.
	TestHost bool
	Purge    bool
	RunID    string
	// Resume is `update apply --resume` (the resume unit, after a reboot).
	Resume bool

	// SPEC-0014 D6: --log-file writes JSON lines with the size rotator
	// instead of standard error ("" = standard error, journald); LogLevel
	// is --log-level (verbosity only).
	LogFile  string
	LogLevel slog.Level
	// Timezone is --timezone (D8): "" detects the host zone at start; the
	// platform validates it and falls back to UTC with a doctor warning.
	Timezone string
	// NoRemoteSettings is --no-remote-settings (D7, D59): the
	// operator-tunable NodeSettings fields keep their local values.
	NoRemoteSettings bool
	// SPEC-0014 D11, D13, D39: --search-skip (directory names search never
	// enters), --pull-timeout, --pull-max-bytes and --no-remote-download.
	SearchSkip       []string
	PullTimeout      time.Duration
	PullMaxBytes     int64
	NoRemoteDownload bool
	// SPEC-0014 D78: --pull-private-allowlist, --pull-plain-http and
	// --pull-max-redirects.
	PullPrivateAllowlist []safehttp.PrivateTarget
	PullPlainHTTP        safehttp.PlainHTTP
	PullMaxRedirects     int
	// SPEC-0017 D10, D11: only the panel sets these, so they have no flag.
	// ExtraOrigins are exact origins as a browser sends them.
	TrustedProxies []netip.Prefix
	Edge           string // clientip.EdgeCloudflare, else no edge
	ExtraOrigins   []string
	// Maintenance is the halvod maintenance subcommand (image-prune or
	// cleanup, SPEC-0014 D24); DryRun is image-prune --dry-run.
	Maintenance string
	DryRun      bool

	// halvod setup-docker (§ 5).
	DockerConfig  string
	UserlandProxy string // "" (not requested), "true" or "false"
	UsernsRemap   string // "" (not requested) or the value, e.g. "default"
	FreshInstall  bool

	// Settings are the flags of the command with their source, in the order
	// of their names (SPEC-0017 D9: a remote setting that is set here is
	// locked, and the panel shows all of them).
	Settings []Setting
}

type values []string

func (v *values) String() string { return strings.Join(*v, ",") }
func (v *values) Set(s string) error {
	if s == "" {
		return errors.New("empty image")
	}
	*v = append(*v, s)
	return nil
}

// Parse parses the halvod command line with the environment forms of the
// flags from the process environment and the env file (SPEC-0014 D52).
func Parse(args []string) (Config, error) {
	return ParseEnv(args, hostEnv())
}

// ParseEnv is Parse with an explicit environment.
func ParseEnv(args []string, env Env) (Config, error) {
	var c Config
	if len(args) == 0 {
		return c, errors.New(commandUsage)
	}
	if isHelp(args[0]) || args[0] == "help" {
		return c, &HelpError{Usage: commandUsage + "\nhalvod <command> -h prints the flags of a command and their defaults.\n"}
	}
	c.Command = args[0]
	rest := args[1:]
	name := c.Command
	switch c.Command {
	case "enroll", "run", "doctor", "uninstall":
	case "maintenance":
		// SPEC-0014 D24: halvod maintenance image-prune [--dry-run] |
		// cleanup, with the run flags (the same env file).
		if len(args) < 2 || (args[1] != "image-prune" && args[1] != "cleanup") {
			if len(args) >= 2 && isHelp(args[1]) {
				return c, &HelpError{Usage: maintenanceUsage + "\n"}
			}
			return c, errors.New(maintenanceUsage)
		}
		c.Maintenance, rest = args[1], args[2:]
		name += " " + c.Maintenance
	case "setup-docker":
		return parseSetupDocker(args[1:], env)
	case "version":
		return parseVersion(args[1:])
	case "update":
		return parseUpdate(args[1:], env)
	default:
		return c, errors.New("unknown halvod command")
	}
	if err := c.readDeployment(env); err != nil {
		return Config{}, err
	}
	f, r := newFlagSet(&c, c.Command)
	if c.Maintenance == "image-prune" {
		f.BoolVar(&c.DryRun, "dry-run", false, "list what image-prune would remove, remove nothing")
	}
	if err := parseFlags(f, rest, name, "invalid halvod flags"); err != nil {
		return Config{}, err
	}
	// SPEC-0014 D52: flag > environment > env file > default.
	cli := given(f)
	if err := applyEnv(f, r, env); err != nil {
		return Config{}, err
	}
	if err := c.checkTestHost(); err != nil {
		return Config{}, err
	}
	c.Settings = settingsOf(f, cli)
	if f.NArg() != 0 || c.StateDir == "" {
		return Config{}, errors.New("unexpected arguments or empty state directory")
	}
	if c.Command == "enroll" {
		token, err := enrollmentToken(r, env)
		if err != nil {
			return Config{}, err
		}
		c.Token = token
		if r.fingerprint != "" {
			if c.Fingerprint, err = enroll.ParseFingerprint(r.fingerprint); err != nil {
				return Config{}, err
			}
		}
		client, err := safehttp.New(safehttp.Config{Authority: c.Panel, Dev: c.Dev})
		if err != nil {
			return Config{}, errors.New("invalid panel authority")
		}
		client.CloseIdleConnections()
		return c, nil
	}
	if c.UID == 0 || c.GID == 0 || c.UID > 4294967294 || c.GID > 4294967294 {
		return Config{}, errors.New("container UID and GID must be nonzero 32-bit IDs")
	}
	first, last, ok := parseRange(r.projectRange)
	if !ok {
		return Config{}, errors.New("--project-id-range must be A-B with 1 ≤ A and B − A ≥ 200")
	}
	c.ProjectFirstID, c.ProjectLastID = first, last
	if err := finishRuntime(&c, r); err != nil {
		return Config{}, err
	}
	if c.DiskCheckInterval < 10*time.Second || c.DiskCheckInterval > time.Hour {
		return Config{}, errors.New("--disk-check-interval must be between 10s and 3600s")
	}
	if c.RepairMaxEntries < 1 || c.RepairMaxEntries > 100000000 || c.RepairMaxDuration < time.Second || c.RepairMaxDuration > 24*time.Hour {
		return Config{}, errors.New("invalid --repair-max-entries or --repair-max-duration")
	}
	// SPEC-0011 D33: the roots are checked against the daemon's own
	// directories here; Docker's data root and the filesystem at start.
	c.MountRoots = r.mountRoots
	if err := mounts.ValidateRoots(c.MountRoots, c.OwnDirs()); err != nil {
		return Config{}, err
	}
	c.CustomNetworks = slices.Clone(r.networks)
	slices.Sort(c.CustomNetworks)
	c.CustomNetworks = slices.Compact(c.CustomNetworks)
	for _, v := range r.mountOwners {
		uid, err := strconv.ParseUint(v, 10, 32)
		if err != nil || uid == 0 || uid > 4294967294 || uid == uint64(c.UID) {
			return Config{}, errors.New("--mount-owner-uid must be a nonzero 32-bit UID other than --container-uid")
		}
		c.MountOwners = append(c.MountOwners, uint32(uid))
	}
	if !filepath.IsAbs(c.MountStagingDir) || filepath.Clean(c.MountStagingDir) != c.MountStagingDir {
		return Config{}, errors.New("--mount-staging-dir must be a clean absolute path")
	}
	if c.Command == "doctor" || c.Command == "uninstall" {
		// The doctor and uninstall use the path flags of run; they open no
		// listener. The doctor reports on the ACME orders of valid settings;
		// invalid ones fail the start of halvod run.
		if c.Command == "doctor" && c.TLSACMEDomain != "" && checkACME(&c) != nil {
			c.TLSACMEDomain = ""
		}
		c, err := finishPaths(c, r.maxCompressed, r.installerMemory, r.installerScratch, r.reserve)
		if err == nil && c.Command == "doctor" {
			err = loadRegistryAuth(&c, r, env)
		}
		if err != nil {
			return Config{}, err
		}
		return c, nil
	}
	if err := checkTLS(&c); err != nil {
		return Config{}, err
	}
	if c.Dev && !loopback(c.Listen) {
		return Config{}, errors.New("dev mode requires a loopback listener")
	}
	// Review S5: --dev never offers SFTP beyond loopback by default; a
	// non-loopback address in --dev must be given explicitly.
	sftpSet := false
	f.Visit(func(fl *flag.Flag) { sftpSet = sftpSet || fl.Name == "sftp-listen" })
	if c.Dev && !sftpSet {
		c.SftpListen = DevSftpListen
	}
	if c.SftpListen != "" {
		if _, _, err := net.SplitHostPort(c.SftpListen); err != nil {
			return Config{}, errors.New("invalid --sftp-listen address")
		}
	}
	if c.DockerRootDir != "" {
		if !c.Dev {
			return Config{}, errors.New("--docker-root-dir is a development override and requires --dev; production probes the root directory Docker reports")
		}
		if !filepath.IsAbs(c.DockerRootDir) {
			return Config{}, errors.New("--docker-root-dir must be an absolute path")
		}
	}
	// Exact images are local-only and have no default (D15): a node that runs
	// the M1 test server passes --allowed-image halvo/test-server:m1.
	c.Images = r.images
	if len(r.prefixes) == 0 {
		r.prefixes = image.DefaultPrefixes()
	}
	c.ImagePrefixes = r.prefixes
	if _, err := image.NewSet(c.Images, c.ImagePrefixes); err != nil {
		return Config{}, errors.New("invalid --allowed-image or --allowed-image-prefix: references need a tag or digest; prefixes name their registry and end with ':' or '/'")
	}
	c, err := finishPaths(c, r.maxCompressed, r.installerMemory, r.installerScratch, r.reserve, r.ipv4, r.ipv6)
	if err != nil {
		return Config{}, err
	}
	if err = loadRegistryAuth(&c, r, env); err != nil {
		return Config{}, err
	}
	return c, nil
}

// commandUsage and maintenanceUsage are the command-level usage lines.
const (
	commandUsage     = "usage: halvod enroll|run|doctor|maintenance|setup-docker|version|uninstall|update [flags]"
	maintenanceUsage = "usage: halvod maintenance image-prune [--dry-run] | cleanup [flags]"
)

// HelpError is the result of -h, -help or --help (TASK-0157 F1): Usage is
// the command's usage line and its flags with their defaults. halvod prints
// it to standard error and exits 2, as the flag package and halvo do.
type HelpError struct{ Usage string }

func (e *HelpError) Error() string { return e.Usage }

func isHelp(arg string) bool { return arg == "-h" || arg == "-help" || arg == "--help" }

// parseFlags parses args on f (whose output is discarded): a help flag
// becomes a *HelpError listing f's flags, any other failure the short
// error invalid, so a typo never prints the whole flag list.
func parseFlags(f *flag.FlagSet, args []string, command, invalid string) error {
	err := f.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		var b strings.Builder
		fmt.Fprintf(&b, "usage: halvod %s [flags]\nflags:\n", command)
		f.SetOutput(&b)
		f.PrintDefaults()
		f.SetOutput(io.Discard)
		return &HelpError{Usage: b.String()}
	}
	if err != nil {
		return errors.New(invalid)
	}
	return nil
}

// rawFlags are the flag values Parse validates and converts.
type rawFlags struct {
	token, tokenFile, envFile, registryAuth, logLevel, fingerprint    string
	images, prefixes, mountRoots, mountOwners, searchSkip, pullAllow  values
	networks                                                          values
	pullMaxBytes, pullPlainHTTP, selfUpdate, installerScratch         string
	reserve, maxCompressed, ipv4, ipv6, installerMemory, projectRange string
}

// newFlagSet defines the flags of enroll, run, doctor and uninstall on c.
func newFlagSet(c *Config, command string) (*flag.FlagSet, *rawFlags) {
	f := flag.NewFlagSet("halvod", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	r := &rawFlags{}
	// SPEC-0014 D52: shell subcommands load the same env file systemd reads.
	f.StringVar(&r.envFile, "env-file", DefaultEnvFile, "env file with HALVOD_* settings; read if it exists; empty reads none")
	f.BoolVar(&c.Dev, "dev", false, "allow cleartext on loopback")
	f.StringVar(&c.StateDir, "state-dir", DefaultStateDir, "daemon state directory (root 0700; SPEC-0012 D53)")
	if command == "enroll" {
		f.StringVar(&c.Panel, "panel", "", "panel authority")
		f.StringVar(&r.token, "token", "", "one-time enrollment token")
		f.StringVar(&r.tokenFile, "token-file", "", "file with the one-time enrollment token, or credential:<name>")
		f.StringVar(&r.fingerprint, "fingerprint", "", "pin the panel's certificate: its SHA-256 as the node page shows it")
		f.BoolVar(&c.Force, "force", false, "replace complete enrollment")
	} else {
		f.StringVar(&c.Listen, "listen", ":8443", "data-path listener (console and File API)")
		f.StringVar(&c.SftpListen, "sftp-listen", SftpListen, "SFTP listener; empty disables SFTP; --dev defaults to "+DevSftpListen)
		f.StringVar(&c.TLSCert, "tls-cert", "", "TLS certificate")
		f.StringVar(&c.TLSKey, "tls-key", "", "TLS private key")
		f.StringVar(&c.TLSACMEDomain, "tls-acme-domain", "", "obtain the data-path certificate for this domain from Let's Encrypt (excludes --tls-cert/--tls-key)")
		f.StringVar(&c.TLSACMEChallenge, "tls-acme-challenge", ChallengeAuto, "how Let's Encrypt checks --tls-acme-domain: tls-alpn-01 (on --listen, needs port 443), http-01 (on --tls-acme-http-listen) or auto (tls-alpn-01 with --listen on port 443, else http-01)")
		f.StringVar(&c.TLSACMEHTTPListen, "tls-acme-http-listen", DefaultACMEHTTPListen, "address that answers http-01, open only during an order; Let's Encrypt always asks port 80 of the domain, so another port or a loopback address needs a web server or router in front that forwards /.well-known/acme-challenge/")
		f.UintVar(&c.UID, "container-uid", 988, "container user ID")
		f.UintVar(&c.GID, "container-gid", 988, "container group ID")
		f.Var(&r.images, "allowed-image", "locally allowed image; repeatable")
		f.StringVar(&c.LogMaxSize, "log-max-size", "10m", "log segment size")
		f.IntVar(&c.LogMaxFile, "log-max-file", 3, "log segments")
		f.StringVar(&r.reserve, "disk-reserve", "1GiB", "minimum free disk reserve")
		f.StringVar(&c.DockerRootDir, "docker-root-dir", "", "dev only: host path whose free space stands for Docker's storage")
		f.StringVar(&c.ResticPath, "restic-path", "/usr/lib/halvo/restic", "verified pinned restic binary")
		f.StringVar(&c.BackupsDir, "backups-dir", DefaultStateDir+"/backups", "node-local backup repository directory")
		f.StringVar(&c.VolumeDir, "volume-dir", DefaultStateDir+"/volumes", "deprecated: SPEC-0002 loop volume images, only read by the automatic migration")
		f.StringVar(&c.ServersDir, "servers-dir", DefaultStateDir+"/servers", "server data directories (XFS with prjquota or ext4 with project,quota for hard quotas)")
		f.StringVar(&r.projectRange, "project-id-range", "1000000-1999999", "project quota IDs A-B (B is reserved for the probe)")
		f.DurationVar(&c.DiskCheckInterval, "disk-check-interval", 60*time.Second, "disk measurement interval in the measured modes (10s–3600s)")
		f.BoolVar(&c.CPUBurst, "cpu-burst", true, "write cpu.max.burst = the CPU quota")
		f.Int64Var(&c.RepairMaxEntries, "repair-max-entries", 2000000, "entry bound of a whole-tree quota repair")
		f.DurationVar(&c.RepairMaxDuration, "repair-max-duration", 5*time.Minute, "time bound of a whole-tree quota repair")
		if command == "doctor" {
			f.BoolVar(&c.JSON, "json", false, "print the checks as JSON")
			f.BoolVar(&c.Probe, "probe", false, "run the quota enforcement probe (writes a probe directory)")
			f.BoolVar(&c.Quick, "quick", false, "only the checks a freshly updated daemon must pass (SPEC-0012 D16)")
		}
		if command == "uninstall" {
			f.BoolVar(&c.Purge, "purge", false, "also delete every server, backup and state directory (asks for a typed confirmation)")
		}
		f.StringVar(&c.ReleaseURL, "release-url", DefaultReleaseURL, "release source of the self-update (https; the panel never supplies it)")
		f.StringVar(&c.UpdateDir, "update-dir", DefaultUpdateDir, "root-only self-update directory (state, staging, cache)")
		f.StringVar(&r.selfUpdate, "self-update", "enabled", "enabled or disabled; disabled: no background release checks or downloads (pre-staging) and update requests from the panel are refused")
		f.StringVar(&c.InstallLogDir, "install-log-dir", DefaultStateDir+"/install-logs", "install logs (0700, files 0600)")
		f.Var(&r.prefixes, "allowed-image-prefix", "pullable image prefix ending with ':' or '/'; repeatable; replaces the defaults")
		f.StringVar(&r.maxCompressed, "image-max-compressed", "4GiB", "largest declared compressed image size")
		f.StringVar(&r.ipv4, "bridge-ipv4-subnet", "172.29.0.0/16", "IPv4 subnet of the halvo bridge; without this setting a new node takes another range if the default is in use")
		f.StringVar(&r.ipv6, "bridge-ipv6-subnet", "fd48:616c:766f::/64", "IPv6 subnet of the halvo bridge; without this setting a new node takes another range if the default is in use")
		f.StringVar(&r.installerMemory, "installer-memory", "1024m", "minimum installer memory")
		f.StringVar(&r.installerScratch, "installer-scratch", "4GiB", "what an installer with a writable root filesystem (package mode) may write outside the server's directory; reserved on Docker's storage while it runs")
		f.StringVar(&c.DockerMode, "docker-mode", DockerRoot, "root, or rootless for a Docker that runs as an unprivileged user (needs --docker-host; set up by node.sh --docker-mode rootless)")
		f.StringVar(&c.DockerHost, "docker-host", "", "socket of Docker as unix:///<path>; default DOCKER_HOST, then /var/run/docker.sock")
		f.StringVar(&c.UsernsRemapUser, "userns-remap-user", "dockremap", "Docker userns-remap user in /etc/subuid and /etc/subgid")
		f.Var(&r.mountRoots, "mount-root", "directory admin mounts may come from (SPEC-0011); repeatable; default none (no mounts)")
		f.Var(&r.mountOwners, "mount-owner-uid", "UID besides root that may own directories below a --mount-root; repeatable")
		f.StringVar(&c.MountStagingDir, "mount-staging-dir", "/run/halvo/mounts", "staging mounts of admin mounts (root 0700)")
		f.BoolVar(&c.DataMountTargets, "allow-data-mount-targets", false, "accept admin mounts at a path below /home/container, among the server's own files (SPEC-0017 D6)")
		f.StringVar(&c.MacvlanParent, "macvlan-parent", "", "interface for the macvlan network mode (SPEC-0013); empty disables macvlan")
		f.BoolVar(&c.AllowHostNetwork, "allow-host-network", false, "offer the host network mode (SPEC-0017 D3): such a server shares the network of this node, and only firewall rules keep it from the node's own services")
		f.Var(&r.networks, "custom-network", "Docker network of this node that a server may join (SPEC-0017 D4), by its name; repeatable; default none")
		f.StringVar(&r.registryAuth, "registry-auth-file", "", "Docker-format registry credentials (path or credential:<name>); default credential:registry-auth if present")
		// SPEC-0014 D6, D7, D8, D59.
		f.StringVar(&c.LogFile, "log-file", "", "write the daemon log as JSON lines to this file with size rotation (50 MiB x 5) instead of standard error (journald)")
		f.StringVar(&r.logLevel, "log-level", "info", "log verbosity: debug, info, warn or error")
		f.StringVar(&c.Timezone, "timezone", "", "IANA time zone of installers and of servers without their own; default the host zone (/etc/timezone, then /etc/localtime)")
		f.BoolVar(&c.NoRemoteSettings, "no-remote-settings", false, "keep the operator-tunable node settings at their local values; the panel cannot change them")
		// SPEC-0014 D11, D13, D39.
		f.Var(&r.searchSkip, "search-skip", "directory name the file search never enters; repeatable; replaces the defaults node_modules, .git, cache, logs")
		f.DurationVar(&c.PullTimeout, "pull-timeout", time.Hour, "overall deadline of one pull from a URL (1m–24h)")
		f.StringVar(&r.pullMaxBytes, "pull-max-bytes", "10GiB", "largest file one pull from a URL may write (1 MiB–1 TiB; the server's free quota bounds it too)")
		// SPEC-0014 D78.
		f.Var(&r.pullAllow, "pull-private-allowlist", "private target that pulls from a URL may reach, as \"HOST PORT\" with an address, a prefix or a DNS name; repeatable; none is an empty list that the panel cannot change; default: the list of the panel")
		f.StringVar(&r.pullPlainHTTP, "pull-plain-http", "off", "whether pulls may use http://: off, private (only targets of --pull-private-allowlist) or all")
		f.IntVar(&c.PullMaxRedirects, "pull-max-redirects", safehttp.DefaultPullRedirects, "redirects one pull from a URL follows (0–10)")
		f.BoolVar(&c.NoRemoteDownload, "no-remote-download", false, "refuse pulls from a URL on this node (pull_disabled)")
	}
	return f, r
}

// The values of --docker-mode.
const (
	DockerRoot     = "root"
	DockerRootless = "rootless"
)

// checkDocker validates --docker-mode, --docker-host and what a rootless Docker
// excludes.
func checkDocker(c Config) error {
	if c.DockerHost != "" {
		socket, ok := strings.CutPrefix(c.DockerHost, "unix://")
		if !ok || !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || strings.ContainsAny(socket, "?#%") {
			return errors.New("--docker-host must be unix:// and a clean absolute path, for example unix:///run/user/995/docker.sock")
		}
	}
	switch c.DockerMode {
	case DockerRoot:
		return nil
	case DockerRootless:
	default:
		return errors.New("--docker-mode must be root or rootless")
	}
	if c.DockerHost == "" {
		return errors.New("--docker-mode rootless needs --docker-host with the socket of the rootless Docker")
	}
	if c.MacvlanParent != "" {
		return errors.New("--macvlan-parent cannot be used with --docker-mode rootless: a rootless Docker has no access to the interfaces of this machine")
	}
	if c.AllowHostNetwork || len(c.CustomNetworks) > 0 {
		return errors.New("--allow-host-network and --custom-network cannot be used with --docker-mode rootless: Halvo cannot isolate such servers in the network of a rootless Docker")
	}
	return nil
}

// The range of --installer-scratch (SPEC-0002 D69).
const (
	minScratch = 256 << 20
	maxScratch = 64 << 30
)

// finishPaths validates the path, size and network flags shared by run and
// doctor.
func finishPaths(c Config, maxCompressed, installerMemory, installerScratch, reserve string, subnets ...string) (Config, error) {
	ipv4, ipv6 := "172.29.0.0/16", "fd48:616c:766f::/64"
	if len(subnets) == 2 {
		ipv4, ipv6 = subnets[0], subnets[1]
	}
	for _, dir := range []string{c.VolumeDir, c.ServersDir, c.InstallLogDir, c.BackupsDir, c.ResticPath} {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
			return Config{}, errors.New("--volume-dir, --servers-dir and --install-log-dir must be clean absolute paths")
		}
	}
	if !filepath.IsAbs(c.UpdateDir) || filepath.Clean(c.UpdateDir) != c.UpdateDir || c.UpdateDir == "/" {
		return Config{}, errors.New("--update-dir must be a clean absolute path")
	}
	if len(c.ReleaseURL) > 512 {
		return Config{}, errors.New("--release-url is too long")
	}
	if c.VolumeDir == c.ServersDir || strings.HasPrefix(c.VolumeDir+"/", c.ServersDir+"/") || strings.HasPrefix(c.ServersDir+"/", c.VolumeDir+"/") {
		return Config{}, errors.New("--volume-dir and --servers-dir must be separate directories")
	}
	if c.BackupsDir == c.ServersDir || strings.HasPrefix(c.BackupsDir+"/", c.ServersDir+"/") || strings.HasPrefix(c.ServersDir+"/", c.BackupsDir+"/") {
		return Config{}, errors.New("--backups-dir must be separate from --servers-dir")
	}
	n, err := Bytes(maxCompressed)
	if err != nil || n == 0 || n > 1<<40 {
		return Config{}, errors.New("invalid --image-max-compressed")
	}
	c.ImageMaxCompressed = n
	if c.InstallerMemory, err = Bytes(installerMemory); err != nil || c.InstallerMemory < 128<<20 || c.InstallerMemory > 65536<<20 {
		return Config{}, errors.New("--installer-memory must be between 128 MiB and 64 GiB")
	}
	if c.InstallerScratch, err = Bytes(installerScratch); err != nil || c.InstallerScratch < minScratch || c.InstallerScratch > maxScratch {
		return Config{}, fmt.Errorf("--installer-scratch must be between %s and %s", units.FormatBytes(minScratch, units.Binary, "en"), units.FormatBytes(maxScratch, units.Binary, "en"))
	}
	if c.BridgeIPv4, err = netip.ParsePrefix(ipv4); err != nil || !c.BridgeIPv4.Addr().Is4() || c.BridgeIPv4 != c.BridgeIPv4.Masked() || c.BridgeIPv4.Bits() > 30 {
		return Config{}, errors.New("--bridge-ipv4-subnet must be an IPv4 network such as 172.29.0.0/16")
	}
	if c.BridgeIPv6, err = netip.ParsePrefix(ipv6); err != nil || !c.BridgeIPv6.Addr().Is6() || c.BridgeIPv6.Addr().Is4In6() || c.BridgeIPv6 != c.BridgeIPv6.Masked() || c.BridgeIPv6.Bits() > 120 {
		return Config{}, errors.New("--bridge-ipv6-subnet must be an IPv6 network such as fd48:616c:766f::/64")
	}
	if c.MacvlanParent != "" && !macvlan.ValidParent(c.MacvlanParent) {
		return Config{}, errors.New("invalid --macvlan-parent interface name")
	}
	if len(c.CustomNetworks) > macvlan.MaxCustomNetworks {
		return Config{}, fmt.Errorf("at most %d --custom-network names", macvlan.MaxCustomNetworks)
	}
	for _, name := range c.CustomNetworks {
		if !network.ValidCustomName(name) || network.ReservedName(name) {
			return Config{}, errors.New("--custom-network takes the name of a Docker network; host, none, default, halvo and halvo-macvlan are reserved")
		}
	}
	if err := checkDocker(c); err != nil {
		return Config{}, err
	}
	if c.UsernsRemapUser == "" || strings.ContainsAny(c.UsernsRemapUser, ":\n/ ") || len(c.UsernsRemapUser) > 32 {
		return Config{}, errors.New("invalid --userns-remap-user")
	}
	n, err = Bytes(c.LogMaxSize)
	if err != nil || n == 0 || n > 1<<30 || c.LogMaxFile < 1 || c.LogMaxFile > 100 {
		return Config{}, errors.New("invalid bounded log options")
	}
	c.LogBytes = n * uint64(c.LogMaxFile)
	c.DiskReserve, err = Bytes(reserve)
	if err != nil || c.DiskReserve < 1<<30 {
		return Config{}, errors.New("disk reserve must be at least 1 GiB")
	}
	return c, nil
}

// finishRuntime validates the runtime-platform flags (SPEC-0014 D6, D8).
func finishRuntime(c *Config, r *rawFlags) error {
	if err := c.LogLevel.UnmarshalText([]byte(r.logLevel)); err != nil || !slices.Contains([]string{"debug", "info", "warn", "error"}, strings.ToLower(r.logLevel)) {
		return errors.New("--log-level must be debug, info, warn or error")
	}
	switch r.selfUpdate {
	case "enabled", "":
	case "disabled":
		c.SelfUpdateDisabled = true
	default:
		return errors.New("--self-update must be enabled or disabled")
	}
	if c.ImageMode {
		c.SelfUpdateDisabled = true // a new version is a new image (SPEC-0017 D14)
	}
	if c.LogFile != "" && (!filepath.IsAbs(c.LogFile) || filepath.Clean(c.LogFile) != c.LogFile || len(c.LogFile) > 4096) {
		return errors.New("--log-file must be a clean absolute path")
	}
	if len(c.Timezone) > 128 {
		return errors.New("--timezone is too long")
	}
	// SPEC-0014 D11: the skip list replaces the defaults; names are plain
	// directory names.
	c.SearchSkip = []string{"node_modules", ".git", "cache", "logs"}
	if len(r.searchSkip) > 0 {
		if len(r.searchSkip) > 64 {
			return errors.New("at most 64 --search-skip names")
		}
		for _, name := range r.searchSkip {
			if name == "" || name == "." || name == ".." || len(name) > 255 || strings.ContainsAny(name, "/\x00") {
				return errors.New("--search-skip takes plain directory names")
			}
		}
		c.SearchSkip = slices.Clone(r.searchSkip)
	}
	// SPEC-0014 D39.
	if c.PullTimeout < time.Minute || c.PullTimeout > 24*time.Hour {
		return errors.New("--pull-timeout must be between 1m and 24h")
	}
	n, err := Bytes(r.pullMaxBytes)
	if err != nil || n < 1<<20 || n > 1<<40 {
		return errors.New("--pull-max-bytes must be between 1 MiB and 1 TiB")
	}
	c.PullMaxBytes = int64(n)
	return finishPulls(c, r)
}

// PullPlainHTTPModes are the values of --pull-plain-http.
var PullPlainHTTPModes = map[string]safehttp.PlainHTTP{"off": safehttp.PlainHTTPOff, "private": safehttp.PlainHTTPPrivate, "all": safehttp.PlainHTTPAll}

// pullAllowNone is the --pull-private-allowlist that opens nothing and keeps
// the list of the panel out.
const pullAllowNone = "none"

// finishPulls validates what pulls may reach (SPEC-0014 D78).
func finishPulls(c *Config, r *rawFlags) error {
	mode, ok := PullPlainHTTPModes[r.pullPlainHTTP]
	if !ok {
		return errors.New("--pull-plain-http must be off, private or all")
	}
	c.PullPlainHTTP = mode
	if c.PullMaxRedirects < 0 || c.PullMaxRedirects > safehttp.MaxRedirectsLimit {
		return errors.New("--pull-max-redirects must be between 0 and 10")
	}
	list := strings.Join(r.pullAllow, ",")
	// An empty value in the environment counts as not set, so the panel's list
	// would apply. pullAllowNone is a list of the node without entries.
	if len(r.pullAllow) == 0 || strings.TrimSpace(list) == pullAllowNone {
		return nil
	}
	ports := map[string][]uint32{}
	var hosts []string
	for entry := range strings.SplitSeq(list, ",") {
		fields := strings.Fields(entry)
		if len(fields) == 1 && fields[0] == pullAllowNone {
			return errors.New("--pull-private-allowlist takes none only without an entry beside it")
		}
		if len(fields) != 2 {
			return errors.New("--pull-private-allowlist takes \"HOST PORT\"")
		}
		port, err := strconv.ParseUint(fields[1], 10, 16)
		if err != nil {
			return errors.New("--pull-private-allowlist takes \"HOST PORT\"")
		}
		host := strings.ToLower(fields[0])
		if ports[host] == nil {
			hosts = append(hosts, host)
		}
		ports[host] = append(ports[host], uint32(port))
	}
	if len(hosts) > safehttp.MaxPrivateTargets {
		return errors.New("at most 32 hosts in --pull-private-allowlist")
	}
	for _, host := range hosts {
		target, err := safehttp.ParsePrivateTarget(host, ports[host])
		if err != nil {
			return fmt.Errorf("--pull-private-allowlist: %q: %w", host, err)
		}
		c.PullPrivateAllowlist = append(c.PullPrivateAllowlist, target)
	}
	return nil
}

// DefaultACMEDir is the daemon's ACME cache (SPEC-0012 D52: root, 0700).
const DefaultACMEDir = DefaultStateDir + "/acme"

// The values of --tls-acme-challenge and the default of
// --tls-acme-http-listen (SPEC-0017 D12).
const (
	ChallengeAuto         = "auto"
	ChallengeTLSALPN01    = acmecert.TLSALPN01
	ChallengeHTTP01       = acmecert.HTTP01
	DefaultACMEHTTPListen = ":80"
)

// checkTLS validates the data-path TLS settings (SPEC-0012 D52): certificate
// files or an ACME domain, never both; cleartext only with --dev on
// loopback. halvod never falls back to cleartext or to a self-signed
// certificate.
func checkTLS(c *Config) error {
	if !slices.Contains([]string{ChallengeAuto, ChallengeTLSALPN01, ChallengeHTTP01}, c.TLSACMEChallenge) {
		return errors.New("--tls-acme-challenge must be auto, tls-alpn-01 or http-01")
	}
	files := c.TLSCert != "" || c.TLSKey != ""
	if c.TLSACMEDomain != "" {
		return checkACME(c)
	}
	if c.TLSCert == "" || c.TLSKey == "" {
		if files || !c.Dev || !loopback(c.Listen) {
			return errors.New("certificate and key required (--tls-cert and --tls-key, or --tls-acme-domain); cleartext needs --dev and a loopback listener")
		}
	}
	return nil
}

// checkACME validates the settings of a data path with --tls-acme-domain and
// resolves the challenge (SPEC-0017 D12). TLS-ALPN-01 is validated on port
// 443 only, so auto uses it when --listen has that port; any other port
// gets HTTP-01, whose listener must not take one of the daemon's own ports.
func checkACME(c *Config) error {
	if c.TLSCert != "" || c.TLSKey != "" {
		return errors.New("--tls-acme-domain and --tls-cert/--tls-key exclude each other; set either an ACME domain or certificate files")
	}
	domain, ok := acmeDomain(c.TLSACMEDomain)
	if !ok {
		return errors.New("--tls-acme-domain must be a DNS name such as node1.example.com (no IP address, wildcard or port)")
	}
	_, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return errors.New("invalid --listen address")
	}
	challenge := c.TLSACMEChallenge
	if challenge == ChallengeAuto {
		challenge = ChallengeHTTP01
		if port == "443" {
			challenge = ChallengeTLSALPN01
		}
	}
	switch challenge {
	case ChallengeTLSALPN01:
		if port != "443" {
			return errors.New("--tls-acme-challenge tls-alpn-01 needs --listen on port 443: the CA validates it on port 443 only; for port " + port + " use --tls-acme-challenge http-01, or --tls-cert and --tls-key")
		}
	case ChallengeHTTP01:
		if err := checkACMEHTTPListen(c, port); err != nil {
			return err
		}
	default:
		return errors.New("--tls-acme-challenge must be auto, tls-alpn-01 or http-01")
	}
	c.TLSACMEDomain, c.TLSACMEChallenge = domain, challenge
	if c.TLSACMEDir == "" {
		c.TLSACMEDir = DefaultACMEDir
	}
	return nil
}

func checkACMEHTTPListen(c *Config, listenPort string) error {
	host, port, err := net.SplitHostPort(c.TLSACMEHTTPListen)
	if err == nil && host != "" {
		_, err = netip.ParseAddr(host)
	}
	if n, e := strconv.ParseUint(port, 10, 16); err != nil || e != nil || n == 0 {
		return errors.New("--tls-acme-http-listen must be a port or an IP address and port such as :80 or 127.0.0.1:8081")
	}
	_, sftpPort, _ := net.SplitHostPort(c.SftpListen)
	if port == listenPort || port == sftpPort {
		return errors.New("--tls-acme-http-listen needs its own port: " + port + " is the port of --listen or --sftp-listen")
	}
	return nil
}

// acmeDomain normalizes an ACME domain: a lower-case DNS name of at least
// two labels, without a trailing dot, IP address, wildcard or port; the
// last label is not numeric.
func acmeDomain(s string) (string, bool) {
	d := strings.ToLower(strings.TrimSuffix(s, "."))
	if len(d) == 0 || len(d) > 253 || !strings.Contains(d, ".") {
		return "", false
	}
	if _, err := strconv.ParseUint(d[strings.LastIndexByte(d, '.')+1:], 10, 64); err == nil {
		return "", false
	}
	for label := range strings.SplitSeq(d, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", false
			}
		}
	}
	return d, true
}

// parseRange parses --project-id-range (§ CLI: B − A ≥ 200).
func parseRange(s string) (uint32, uint32, bool) {
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0, false
	}
	first, err1 := strconv.ParseUint(a, 10, 32)
	last, err2 := strconv.ParseUint(b, 10, 32)
	if err1 != nil || err2 != nil || first < 1 || last < first+200 || last >= 1<<32-1 {
		return 0, 0, false
	}
	return uint32(first), uint32(last), true
}

// Self-update defaults (SPEC-0012 D15, D16). The release host is the
// reserved, never-resolving placeholder until ADR-0016 names the download
// host (TASK-0111 decision 8).
const (
	DefaultReleaseURL = "https://get.halvo.dev"
	DefaultUpdateDir  = DefaultStateDir
)

// DefaultStateDir is halvod's own state root (SPEC-0012 D53: root 0700,
// separate from the panel's /var/lib/halvo, so one host can run both). The
// default servers, backups, install-log and volume directories, the
// self-update state (D16, D38(8)) and the ACME cache (D52) live below it.
const DefaultStateDir = "/var/lib/halvod"

// parseVersion parses `halvod version [--json]` (SPEC-0012 D32, D45(2)).
func parseVersion(args []string) (Config, error) {
	c := Config{Command: "version"}
	f := flag.NewFlagSet("halvod version", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(&c.JSON, "json", false, "print version, contract and release key IDs as JSON")
	if err := parseFlags(f, args, "version", "invalid halvod version flags"); err != nil {
		return Config{}, err
	}
	if f.NArg() != 0 {
		return Config{}, errors.New("invalid halvod version flags")
	}
	return c, nil
}

// parseUpdate parses `halvod update apply --update-dir DIR --run-id ID`,
// the transient updater unit's command line (SPEC-0012 D16, D34).
func parseUpdate(args []string, env Env) (Config, error) {
	const updateUsage = "usage: halvod update apply --update-dir DIR --run-id ID"
	if len(args) == 0 || args[0] != "apply" {
		if len(args) > 0 && isHelp(args[0]) {
			return Config{}, &HelpError{Usage: updateUsage + "\n"}
		}
		return Config{}, errors.New(updateUsage)
	}
	c := Config{Command: "update-apply"}
	if err := errors.Join(c.readDeployment(env), c.checkTestHost()); err != nil {
		return Config{}, err
	}
	f := flag.NewFlagSet("halvod update apply", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.UpdateDir, "update-dir", DefaultUpdateDir, "root-only self-update directory")
	f.StringVar(&c.RunID, "run-id", "", "the staged run")
	f.BoolVar(&c.Resume, "resume", false, "take over an interrupted swap of the run")
	if err := parseFlags(f, args[1:], "update apply", "invalid halvod update apply flags"); err != nil {
		return Config{}, err
	}
	if f.NArg() != 0 || c.RunID == "" {
		return Config{}, errors.New("invalid halvod update apply flags")
	}
	if !filepath.IsAbs(c.UpdateDir) || filepath.Clean(c.UpdateDir) != c.UpdateDir {
		return Config{}, errors.New("--update-dir must be a clean absolute path")
	}
	return c, nil
}

// parseSetupDocker parses `halvod setup-docker` (§ 5).
func parseSetupDocker(args []string, env Env) (Config, error) {
	c := Config{Command: "setup-docker"}
	if err := errors.Join(c.readDeployment(env), c.checkTestHost()); err != nil {
		return Config{}, err
	}
	f := flag.NewFlagSet("halvod setup-docker", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&c.DockerConfig, "config", "/etc/docker/daemon.json", "Docker daemon configuration file")
	f.StringVar(&c.UserlandProxy, "userland-proxy", "false", "requested userland-proxy value (true or false)")
	f.StringVar(&c.UsernsRemap, "userns-remap", "default", "requested userns-remap value")
	f.BoolVar(&c.FreshInstall, "fresh-install", false, "write the file (only on a freshly installed Docker)")
	if err := parseFlags(f, args, "setup-docker", "invalid halvod setup-docker flags"); err != nil {
		return Config{}, err
	}
	if f.NArg() != 0 {
		return Config{}, errors.New("invalid halvod setup-docker flags")
	}
	if c.UserlandProxy != "true" && c.UserlandProxy != "false" {
		return Config{}, errors.New("--userland-proxy must be true or false")
	}
	if c.UsernsRemap == "" || len(c.UsernsRemap) > 64 || strings.ContainsAny(c.UsernsRemap, "\"\\\n\x00") {
		return Config{}, errors.New("invalid --userns-remap")
	}
	if !filepath.IsAbs(c.DockerConfig) || filepath.Clean(c.DockerConfig) != c.DockerConfig {
		return Config{}, errors.New("--config must be a clean absolute path")
	}
	return c, nil
}

// PanelStateDir is the panel package's state root (SPEC-0012 D53). On a
// host that runs panel and node together it holds the panel's master key,
// so it is refused as a --mount-root like the daemon's own directories.
const PanelStateDir = "/var/lib/halvo"

// OwnDirs are the daemon's own directories no --mount-root may be, lie
// beneath or contain (SPEC-0011 D33): state (config and keys), servers,
// backups, volumes, install logs, the TLS certificate and key directories
// and the panel's state root (D53).
func (c Config) OwnDirs() []string {
	dirs := []string{c.StateDir, c.ServersDir, c.BackupsDir, c.VolumeDir, c.InstallLogDir, c.MountStagingDir, PanelStateDir}
	if c.UpdateDir != "" {
		dirs = append(dirs, c.UpdateDir)
	}
	if c.TLSACMEDir != "" {
		dirs = append(dirs, c.TLSACMEDir)
	}
	for _, file := range []string{c.TLSCert, c.TLSKey} {
		if file != "" {
			if abs, err := filepath.Abs(file); err == nil {
				dirs = append(dirs, filepath.Dir(abs))
			}
		}
	}
	return dirs
}

func loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

func Bytes(s string) (uint64, error) {
	value := strings.ToLower(s)
	mult := uint64(1)
	for _, unit := range []struct {
		suffix string
		mult   uint64
	}{{"gib", 1 << 30}, {"mib", 1 << 20}, {"kib", 1 << 10}, {"g", 1 << 30}, {"m", 1 << 20}, {"k", 1 << 10}} {
		if strings.HasSuffix(value, unit.suffix) {
			value = strings.TrimSuffix(value, unit.suffix)
			mult = unit.mult
			break
		}
	}
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || n > (^uint64(0))/mult {
		return 0, errors.New("invalid byte size")
	}
	return n * mult, nil
}
