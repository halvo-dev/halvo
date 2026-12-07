package backups

import (
	"context"
	"encoding/json"
	"net"
	"strconv"

	"github.com/jackc/pgx/v5"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/eggs/format"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// describeServerTx captures the exact bounded public description sent to the
// snapshot. Hidden variables never leave the panel in this document.
func (s *Service) describeServerTx(ctx context.Context, tx pgx.Tx, server string) ([]byte, error) {
	var d openapi.BackupServerDescription
	var definition []byte
	err := tx.QueryRow(ctx, `SELECT s.name,s.egg_id,e.version,s.image_label,s.startup_label,s.container_port,s.memory_mib,s.cpu_percent,s.disk_mib,s.unlimited_cpu,s.unlimited_disk,e.definition FROM servers.servers s JOIN eggs.eggs e ON e.id=s.egg_id WHERE s.id=$1`, server).Scan(&d.Name, &d.EggId, &d.EggVersion, &d.ImageLabel, &d.StartupLabel, &d.ContainerPort, &d.Limits.MemoryMib, &d.Limits.CpuPercent, &d.Limits.DiskMib, &d.Limits.Unlimited.Cpu, &d.Limits.Unlimited.Disk, &definition)
	if err != nil {
		return nil, err
	}
	d.Format = "halvo.server-description/v1"
	d.CreatedAt = s.Clock.Now()
	d.Allocations = []string{}
	d.Variables = make([]struct {
		EnvName string `json:"env_name"`
		Value   string `json:"value"`
	}, 0)
	var def format.Definition
	if err := json.Unmarshal(definition, &def); err != nil {
		return nil, err
	}
	visible := map[string]bool{}
	for _, v := range def.Variables {
		visible[v.EnvName] = v.UserAccess != "hidden"
	}
	rows, err := tx.Query(ctx, `SELECT env_name,value FROM servers.server_variables WHERE server_id=$1 ORDER BY env_name`, server)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name, value string
		if err := rows.Scan(&name, &value); err != nil {
			rows.Close()
			return nil, err
		}
		if visible[name] {
			d.Variables = append(d.Variables, struct {
				EnvName string `json:"env_name"`
				Value   string `json:"value"`
			}{name, value})
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `SELECT ip::text,port FROM infra.allocations WHERE server_id=$1 ORDER BY id LIMIT 100`, server)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var ip string
		var port int
		if err := rows.Scan(&ip, &port); err != nil {
			rows.Close()
			return nil, err
		}
		d.Allocations = append(d.Allocations, net.JoinHostPort(ip, strconv.Itoa(port)))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(d)
	if err != nil {
		return nil, err
	}
	if len(data) > 256<<10 {
		return nil, validation("/description")
	}
	return data, nil
}

// Description returns the public document retained with a successful snapshot.
// It is also available for orphaned repositories, without restic network I/O.
func (s *Service) Description(ctx context.Context, sub authz.Subject, id string) (openapi.BackupServerDescription, error) {
	var out openapi.BackupServerDescription
	if err := s.checkBackup(ctx, sub, permissions.AdminBackupsManage, id); err != nil {
		return out, err
	}
	var data []byte
	var state string
	if err := s.Pool.QueryRow(ctx, `SELECT description,state FROM backups.backups WHERE id=$1 AND deleted_at IS NULL`, id).Scan(&data, &state); err != nil {
		return out, domainError(err)
	}
	if state != "succeeded" {
		return out, problem.New(apierrors.BackupNotReady, "The backup is not ready.")
	}
	if len(data) == 0 || len(data) > 256<<10 {
		return out, unavailable()
	}
	if err := json.Unmarshal(data, &out); err != nil {
		return out, unavailable()
	}
	return out, nil
}
