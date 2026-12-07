// Package gatewayctl is the privilege boundary of the backup gateway units
// (SPEC-0012 D55; SPEC-0006 D3, D71, D87). The panel and the gateway proxy
// run as user halvo with NoNewPrivileges and never call systemctl: they
// queue a request (Client.Do) in the spool directory, and the root helper
// `halvo backup-gateway-helper` (halvo-gateway.path → halvo-gateway.service)
// handles it (Helper.Run). The helper accepts only start, restart and
// reload of exactly halvo-backup-gateway@bkt_<id>.service and
// halvo-backup-gateway-proxy@bkt_<id>.service for gateway targets the panel
// database knows; before it starts an upstream of a gateway_disk target it
// writes a ReadWritePaths= drop-in for the target's canonical root. Invalid
// requests are logged and dropped.
package gatewayctl

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"

	"github.com/halvo/halvo/internal/shared/strictjson"

	"github.com/halvo/halvo/internal/shared/ids"
)

// The fixed file system layout (D55). The spool's three directories share
// one parent, so a request moves from TempDir into SpoolDir, and the helper
// moves a poison entry into QuarantineDir, with one rename on one mount
// (a unit's separate ReadWritePaths= would be separate bind mounts).
const (
	// SpoolRoot is the spool's root-owned parent (0755, re-check N1): the
	// panel user writes in SpoolDir and TempDir but cannot rename them.
	SpoolRoot = "/var/lib/halvo/gateway-spool"
	// SpoolDir holds the complete requests (halvo 0750). The helper removes
	// every entry it reads, so halvo-gateway.path (DirectoryNotEmpty=) sees
	// an empty directory between runs.
	SpoolDir = SpoolRoot + "/requests"
	// TempDir is where a request is written before it is renamed into
	// SpoolDir (halvo 0700), so SpoolDir never holds a partial request.
	TempDir = SpoolRoot + "/tmp"
	// QuarantineDir holds spool entries the helper cannot remove (root
	// 0700, review R3).
	QuarantineDir = SpoolRoot + "/quarantine"
	// ResultDir holds the helper's result per request (root 0755, the
	// helper unit's RuntimeDirectory=halvo-gateway).
	ResultDir = "/run/halvo-gateway/results"
	// DropInRoot is where the helper writes the runtime drop-ins.
	DropInRoot = "/run/systemd/system"
)

// MaxRequestBytes bounds a request (S-07).
const MaxRequestBytes = 1024

// Units of a target.
const (
	UnitUpstream = "upstream"
	UnitProxy    = "proxy"
)

// Verbs the helper accepts; reload runs `systemctl reload-or-restart`, so a
// stopped instance starts.
const (
	VerbStart   = "start"
	VerbRestart = "restart"
	VerbReload  = "reload"
)

// Request is one queued unit operation: {target_id, unit, verb}.
type Request struct {
	TargetID string `json:"target_id"`
	Unit     string `json:"unit"`
	Verb     string `json:"verb"`
}

var errRequest = errors.New("gatewayctl: invalid request")

// Validate checks the target ID, unit and verb.
func (r Request) Validate() error {
	if !ids.Valid(ids.BackupTarget, r.TargetID) {
		return fmt.Errorf("%w: target id", errRequest)
	}
	if r.Unit != UnitUpstream && r.Unit != UnitProxy {
		return fmt.Errorf("%w: unit", errRequest)
	}
	if r.Verb != VerbStart && r.Verb != VerbRestart && r.Verb != VerbReload {
		return fmt.Errorf("%w: verb", errRequest)
	}
	return nil
}

// UnitName is the systemd unit of a valid request.
func (r Request) UnitName() string {
	if r.Unit == UnitProxy {
		return "halvo-backup-gateway-proxy@" + r.TargetID + ".service"
	}
	return "halvo-backup-gateway@" + r.TargetID + ".service"
}

// ParseRequest decodes a request strictly: one JSON object of at most
// MaxRequestBytes with exactly the three members, then Validate.
func ParseRequest(data []byte) (Request, error) {
	if len(data) > MaxRequestBytes {
		return Request{}, fmt.Errorf("%w: larger than %d bytes", errRequest, MaxRequestBytes)
	}
	var r Request
	if err := strictjson.UnmarshalKnown(data, &r, strictjson.Limits{MaxDepth: 1}); err != nil {
		return Request{}, fmt.Errorf("%w: %w", errRequest, err)
	}
	return r, r.Validate()
}

// requestName is a spool entry: 32 hex characters and .json; the result
// has the same name without the extension.
var requestName = regexp.MustCompile(`^([0-9a-f]{32})\.json$`)

func newName() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Results the helper writes.
const (
	ResultOK      = "ok"
	ResultRefused = "refused"
	ResultFailed  = "failed"
)
