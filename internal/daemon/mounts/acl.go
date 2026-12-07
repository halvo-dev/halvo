package mounts

import (
	"encoding/binary"
	"errors"
	"io/fs"
)

// POSIX ACL xattr encoding (system.posix_acl_access, linux/posix_acl_xattr.h).
const (
	aclVersion  = 2
	aclUserObj  = 0x01
	aclUser     = 0x02
	aclGroupObj = 0x04
	aclGroup    = 0x08
	aclMask     = 0x10
	aclOther    = 0x20
	aclWrite    = 0x02
	maxACLBytes = 4 + 8*1024
)

var errACL = errors.New("mounts: malformed POSIX ACL")

// Facts are the ownership facts of one directory of a mount source path.
type Facts struct {
	UID, GID uint32
	Mode     fs.FileMode // permission bits
	// ACL is the raw system.posix_acl_access value (nil: none).
	ACL []byte
}

// containerWritable reports why the container identity could write a
// directory (nil: it cannot). The owner must not be a container ID (it
// could change the mode); others, a container group and every ACL entry of
// a container ID must not have write (D16, D33). The ACL mask is ignored:
// a write bit of a container ID refuses even when masked.
func containerWritable(f Facts, id Identity) error {
	switch {
	case id.uid(f.UID):
		return errors.New("directory owned by a container ID")
	case f.Mode&0o002 != 0:
		return errors.New("directory writable by others")
	case f.Mode&0o020 != 0 && id.gid(f.GID):
		return errors.New("directory writable by a container group")
	}
	if f.ACL == nil {
		return nil
	}
	if len(f.ACL) < 4 || len(f.ACL) > maxACLBytes || (len(f.ACL)-4)%8 != 0 || binary.LittleEndian.Uint32(f.ACL) != aclVersion {
		return errACL
	}
	for entry := f.ACL[4:]; len(entry) > 0; entry = entry[8:] {
		tag, perm, who := binary.LittleEndian.Uint16(entry), binary.LittleEndian.Uint16(entry[2:]), binary.LittleEndian.Uint32(entry[4:])
		write := perm&aclWrite != 0
		switch tag {
		case aclUserObj, aclMask:
		case aclUser:
			if write && id.uid(who) {
				return errors.New("ACL grants write to a container user")
			}
		case aclGroupObj:
			if write && id.gid(f.GID) {
				return errors.New("ACL grants write to a container group")
			}
		case aclGroup:
			if write && id.gid(who) {
				return errors.New("ACL grants write to a container group")
			}
		case aclOther:
			if write {
				return errors.New("ACL grants write to others")
			}
		default:
			return errACL
		}
	}
	return nil
}
