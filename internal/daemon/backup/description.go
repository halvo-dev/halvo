package backup

import (
	"bytes"
	"encoding/json"
	"net/netip"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/halvo/halvo/internal/shared/strictjson"

	filetypes "github.com/halvo/halvo/gen/backup"
	"github.com/halvo/halvo/internal/daemon/resources"
	"github.com/halvo/halvo/internal/shared/ids"
)

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Description rejects duplicate/case-folded/unknown fields and bounded values
// before the metadata is ever written. Redacted variables are checked by the
// server actor against its authenticated ServerSpec as well.
func Description(b []byte) (filetypes.ServerDescription, error) {
	var out filetypes.ServerDescription
	if len(b) == 0 || len(b) > 256<<10 || !utf8.Valid(b) {
		return out, invalid()
	}
	// strictjson refuses duplicate names, lone surrogates, trailing data and
	// nesting beyond six levels.
	d, err := strictjson.NewDecoder(b, strictjson.Limits{MaxDepth: 6})
	if err != nil {
		return out, invalid()
	}
	var value func() (any, error)
	value = func() (any, error) {
		token, err := d.Token()
		if err != nil {
			return nil, invalid()
		}
		switch token {
		case json.Delim('{'):
			m := map[string]any{}
			for d.More() {
				k, e := d.Token()
				if e != nil {
					return nil, invalid()
				}
				s, _ := k.(string)
				v, e := value()
				if e != nil {
					return nil, e
				}
				m[s] = v
			}
			_, e := d.Token()
			return m, e
		case json.Delim('['):
			a := make([]any, 0)
			for d.More() {
				v, e := value()
				if e != nil {
					return nil, e
				}
				a = append(a, v)
				if len(a) > 100 {
					return nil, invalid()
				}
			}
			_, e := d.Token()
			return a, e
		}
		return token, nil
	}
	v, err := value()
	if err != nil {
		return out, invalid()
	}
	if d.End() != nil {
		return out, invalid()
	}
	m, ok := v.(map[string]any)
	if !ok || !exact(m, "format", "name", "egg_id", "egg_version", "image_label", "startup_label", "variables", "limits", "container_port", "allocations", "created_at") {
		return out, invalid()
	}
	limits, ok := m["limits"].(map[string]any)
	if !ok || !exact(limits, "memory_mib", "cpu_percent", "disk_mib", "unlimited") {
		return out, invalid()
	}
	u, ok := limits["unlimited"].(map[string]any)
	if !ok || !exact(u, "cpu", "disk") {
		return out, invalid()
	}
	vars, ok := m["variables"].([]any)
	if !ok && m["variables"] != nil {
		return out, invalid()
	}
	if m["variables"] == nil || len(vars) > 64 {
		return out, invalid()
	}
	for _, v := range vars {
		m, ok := v.(map[string]any)
		_, stringValue := m["value"].(string)
		if !ok || !stringValue || !exact(m, "env_name", "value") {
			return out, invalid()
		}
	}
	typed := json.NewDecoder(bytes.NewReader(b))
	typed.DisallowUnknownFields()
	if typed.Decode(&out) != nil {
		return out, invalid()
	}
	short := func(s string) bool { return utf8.RuneCountInString(s) > 0 && utf8.RuneCountInString(s) <= 64 }
	if out.Format != "halvo.server-description/v1" || !short(out.Name) || !short(out.ImageLabel) || !short(out.StartupLabel) || out.EggId != nil && !ids.Valid(ids.Egg, *out.EggId) || out.EggVersion != nil && *out.EggVersion < 1 || out.ContainerPort < 1024 || out.ContainerPort > 65535 || out.Limits.MemoryMib < 128 || out.Limits.MemoryMib > resources.MaxMemoryMiB || out.Limits.CpuPercent < 10 || out.Limits.CpuPercent > 6400 || out.Limits.DiskMib < 256 || out.Limits.DiskMib > 1048576 {
		return out, invalid()
	}
	if _, e := time.Parse(time.RFC3339Nano, out.CreatedAt); e != nil {
		return out, invalid()
	}
	if _, ok := u["cpu"].(bool); !ok {
		return out, invalid()
	}
	if _, ok := u["disk"].(bool); !ok {
		return out, invalid()
	}
	seen := map[string]bool{}
	for _, v := range out.Variables {
		if !envName.MatchString(v.EnvName) || len(v.EnvName) > 128 || utf8.RuneCountInString(v.Value) > 16384 || seen[v.EnvName] {
			return out, invalid()
		}
		seen[v.EnvName] = true
	}
	if m["allocations"] == nil || len(out.Allocations) > 100 {
		return out, invalid()
	}
	for _, a := range out.Allocations {
		if len(a) > 64 {
			return out, invalid()
		}
		if _, e := netip.ParseAddrPort(a); e != nil {
			return out, invalid()
		}
	}
	return out, nil
}
func exact(m map[string]any, keys ...string) bool {
	if len(m) != len(keys) {
		return false
	}
	for _, k := range keys {
		if _, ok := m[k]; !ok {
			return false
		}
	}
	return true
}
