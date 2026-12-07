// Package ids generates and parses Halvo's prefixed IDs (SPEC-0001 § Contract
// delta): a type prefix, an underscore and a UUIDv7 (RFC 9562) encoded as 26
// lowercase Crockford base32 characters, for example
// "srv_01jd6x1q3hf8r9e3t5x4mbz7kq".
//
// The encoding preserves the byte order of the UUID, so IDs of one prefix sort
// lexicographically by creation time. IDs from one Generator are strictly
// increasing even within one millisecond (RFC 9562 §6.2, method 1: a 12-bit
// counter seeded randomly in each new millisecond).
package ids

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// Prefix is the type prefix of an ID, without the underscore.
type Prefix string

// The prefixes used in M1.
const (
	User    Prefix = "usr"
	Node    Prefix = "node"
	Server  Prefix = "srv"
	Command Prefix = "cmd"
	Key     Prefix = "key"
)

// The prefixes added by SPEC-0002 (EggID, EggImportID).
const (
	Egg       Prefix = "egg"
	EggImport Prefix = "eim"
)

// The prefix added by SPEC-0003 (FileOperationID, a daemon compress or
// extract job).
const FileOperation Prefix = "fop"

// The prefixes added by SPEC-0005: AllocationID (an IP and port pair of a
// node) and SubuserID (a server-local, opaque subuser membership that never
// reveals the user ID, D52).
const (
	Alloc   Prefix = "alloc"
	Subuser Prefix = "sub"
)

// The prefixes added by SPEC-0006 for backup resources and durable operations.
const (
	Backup           Prefix = "bkp"
	BackupTarget     Prefix = "bkt"
	BackupRepository Prefix = "brp"
	Restore          Prefix = "rst"
	BackupDownload   Prefix = "bdl"
	BackupComparison Prefix = "bcm"
	BackupAttempt    Prefix = "bat"
	RecoveryRotation Prefix = "rot"
	RepositoryLease  Prefix = "bls"
)

// The prefixes added by SPEC-0007 for schedules and databases.
const (
	Schedule          Prefix = "sch"
	Task              Prefix = "tsk"
	ScheduleRun       Prefix = "run"
	DatabaseHost      Prefix = "dbh"
	Database          Prefix = "db"
	DatabaseOperation Prefix = "dbo"
)

// The prefixes added by SPEC-0008 for webhooks and deliveries.
const (
	Webhook         Prefix = "whk"
	WebhookDelivery Prefix = "whd"
)

// The prefixes added by SPEC-0009 for authentication and account
// resources (TASK-0080); API keys keep Key (D85).
const (
	Passkey           Prefix = "pk"
	IdentityProvider  Prefix = "idp"
	Identity          Prefix = "ido"
	SSHKey            Prefix = "sshk"
	Session           Prefix = "ses"
	Ticket            Prefix = "tkt"
	WebAuthnChallenge Prefix = "wac"
)

// Role is the admin role prefix added by SPEC-0010 (TASK-0090, D1).
const Role Prefix = "rol"

// The prefixes added by SPEC-0011 (TASK-0103): server transfers, transfer
// batches and admin-defined mounts.
const (
	Transfer      Prefix = "trf"
	TransferBatch Prefix = "tfb"
	Mount         Prefix = "mnt"
)

// The prefixes added by SPEC-0012 (TASK-0111, D45(5), D47(5)): update runs
// (upd; run is ScheduleRun) and egg index sources.
const (
	UpdateRun      Prefix = "upd"
	EggIndexSource Prefix = "eis"
)

// The prefixes added by SPEC-0013 (TASK-0120, D13, D14): in-app
// notifications and admin banners.
const (
	Notification Prefix = "ntf"
	Banner       Prefix = "bnr"
)

// SPEC-0014 D34 (TASK-0128): a daemon download session of the File API.
const DownloadSession Prefix = "dls"

// Prefixes returns every known prefix.
func Prefixes() []Prefix {
	return []Prefix{User, Node, Server, Command, Key, Egg, EggImport, FileOperation, Alloc, Subuser, Backup, BackupTarget, BackupRepository, Restore, BackupDownload, BackupComparison, BackupAttempt, RecoveryRotation, RepositoryLease, Schedule, Task, ScheduleRun, DatabaseHost, Database, DatabaseOperation, Webhook, WebhookDelivery, Passkey, IdentityProvider, Identity, SSHKey, Session, Ticket, WebAuthnChallenge, Role, Transfer, TransferBatch, Mount, UpdateRun, EggIndexSource, Notification, Banner, DownloadSession}
}

func (p Prefix) known() bool {
	for _, k := range Prefixes() {
		if p == k {
			return true
		}
	}
	return false
}

// EncodedLen is the length of the encoded UUID after the prefix.
const EncodedLen = 26

// alphabet is Crockford's base32 in lowercase. It is in ASCII order, which
// keeps the encoding order-preserving.
const alphabet = "0123456789abcdefghjkmnpqrstvwxyz"

var decodeMap = func() [256]byte {
	var m [256]byte
	for i := range m {
		m[i] = 0xff
	}
	for i := 0; i < len(alphabet); i++ {
		m[alphabet[i]] = byte(i)
	}
	return m
}()

// UUID is a 16-byte UUID.
type UUID [16]byte

// Time returns the millisecond timestamp of a UUIDv7.
func (u UUID) Time() time.Time {
	var b [8]byte
	copy(b[2:], u[:6])
	return time.UnixMilli(int64(binary.BigEndian.Uint64(b[:]))).UTC() //nolint:gosec // 48-bit value always fits
}

// ErrInvalid is returned (wrapped) by Parse for every malformed ID.
var ErrInvalid = errors.New("ids: invalid id")

// Generator creates UUIDv7 IDs. The zero value is not usable; use
// NewGenerator. A Generator is safe for concurrent use.
type Generator struct {
	now func() time.Time

	mu     sync.Mutex
	lastMS int64
	seq    uint16 // 12-bit counter within lastMS
}

// NewGenerator returns a Generator that reads the time from now. A nil now
// uses time.Now.
func NewGenerator(now func() time.Time) *Generator {
	if now == nil {
		now = time.Now
	}
	return &Generator{now: now}
}

var defaultGenerator = NewGenerator(nil)

// New returns a new ID with prefix p from the default generator. It panics if
// p is not a known prefix, which is a programming error.
func New(p Prefix) string { return defaultGenerator.New(p) }

// New returns a new ID with prefix p. It panics if p is not a known prefix.
func (g *Generator) New(p Prefix) string {
	if !p.known() {
		panic(fmt.Sprintf("ids: unknown prefix %q", p))
	}
	u := g.NewUUID()
	return string(p) + "_" + encode(u)
}

// NewUUID returns a new UUIDv7.
func (g *Generator) NewUUID() UUID {
	var u UUID
	_, _ = rand.Read(u[:]) // crypto/rand.Read never returns an error

	g.mu.Lock()
	ms := g.now().UnixMilli()
	if ms <= g.lastMS {
		// Same millisecond or a clock that went backwards: keep the last
		// timestamp and count up, so IDs stay strictly increasing.
		ms = g.lastMS
		g.seq++
		if g.seq > 0x0fff {
			ms++ // counter overflow: borrow the next millisecond
			g.seq = binary.BigEndian.Uint16(u[6:8]) & 0x07ff
		}
	} else {
		// New millisecond: seed the counter randomly in the lower half,
		// leaving room to count up (RFC 9562 §6.2).
		g.seq = binary.BigEndian.Uint16(u[6:8]) & 0x07ff
	}
	g.lastMS = ms
	seq := g.seq
	g.mu.Unlock()

	var ts [8]byte
	binary.BigEndian.PutUint64(ts[:], uint64(ms))
	copy(u[:6], ts[2:])
	u[6] = 0x70 | byte(seq>>8)&0x0f
	u[7] = byte(seq & 0xff)
	u[8] = 0x80 | u[8]&0x3f // RFC 9562 variant
	return u
}

// Parse checks that s is an ID with prefix p and returns its UUID. It rejects
// other prefixes, wrong lengths, characters outside the lowercase alphabet,
// encodings that overflow 128 bits and UUIDs that are not version 7.
func Parse(p Prefix, s string) (UUID, error) {
	if !p.known() {
		return UUID{}, fmt.Errorf("%w: unknown prefix %q", ErrInvalid, p)
	}
	rest, ok := strings.CutPrefix(s, string(p)+"_")
	if !ok {
		return UUID{}, fmt.Errorf("%w: want prefix %q", ErrInvalid, string(p)+"_")
	}
	u, err := decode(rest)
	if err != nil {
		return UUID{}, err
	}
	if u[6]>>4 != 7 || u[8]>>6 != 0b10 {
		return UUID{}, fmt.Errorf("%w: not a UUIDv7", ErrInvalid)
	}
	return u, nil
}

// Valid reports whether s is a well-formed ID with prefix p.
func Valid(p Prefix, s string) bool {
	_, err := Parse(p, s)
	return err == nil
}

// encode writes the 128 bits as 26 base32 digits; the first digit carries
// only the top 3 bits (2 bits of padding).
func encode(u UUID) string {
	hi := binary.BigEndian.Uint64(u[:8])
	lo := binary.BigEndian.Uint64(u[8:])
	var out [EncodedLen]byte
	for i := EncodedLen - 1; i >= 0; i-- {
		out[i] = alphabet[lo&0x1f]
		lo = lo>>5 | hi<<59
		hi >>= 5
	}
	return string(out[:])
}

func decode(s string) (UUID, error) {
	if len(s) != EncodedLen {
		return UUID{}, fmt.Errorf("%w: want %d characters after the prefix", ErrInvalid, EncodedLen)
	}
	var hi, lo uint64
	for i := 0; i < EncodedLen; i++ {
		d := decodeMap[s[i]]
		if d == 0xff {
			return UUID{}, fmt.Errorf("%w: invalid character at %d", ErrInvalid, i)
		}
		if i == 0 && d > 7 {
			return UUID{}, fmt.Errorf("%w: value exceeds 128 bits", ErrInvalid)
		}
		hi = hi<<5 | lo>>59
		lo = lo<<5 | uint64(d)
	}
	var u UUID
	binary.BigEndian.PutUint64(u[:8], hi)
	binary.BigEndian.PutUint64(u[8:], lo)
	return u, nil
}
