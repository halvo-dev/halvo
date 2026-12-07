package backups

import (
	"time"

	"github.com/halvo/halvo/internal/shared/recovery"
	"github.com/halvo/halvo/internal/shared/secret"
)

// RecoveryAdapter delegates cryptography and the closed file parser to TASK-0053.
type RecoveryAdapter struct{}

// Wrap adds only informational metadata to the shared HPKE envelope.
func (RecoveryAdapter) Wrap(public []byte, repository string, password secret.Secret, origin string, created time.Time) ([]byte, error) {
	f, err := recovery.Wrap(recovery.PublicKey(public), repository, password)
	if err != nil {
		return nil, err
	}
	f.OriginServerId = origin
	f.CreatedAt = created.UTC().Format(time.RFC3339Nano)
	return f.MarshalJSON()
}
