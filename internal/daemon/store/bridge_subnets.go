package store

import (
	"context"
	"fmt"
	"net/netip"
)

// BridgeSubnet is a subnet that halvod chose for its Docker network, or the zero
// value. It is Confirmed once Docker had a network with it.
type BridgeSubnet struct {
	Subnet    netip.Prefix
	Confirmed bool
}

// BridgeSubnets are the subnets that halvod chose (TASK-0710).
type BridgeSubnets struct{ IPv4, IPv6 BridgeSubnet }

// An older halvod does not read the table.
const bridgeSubnetsSchema = `CREATE TABLE IF NOT EXISTS bridge_subnets (family INTEGER PRIMARY KEY CHECK(family IN (4,6)),subnet TEXT NOT NULL,confirmed INTEGER NOT NULL);`

func (b *BridgeSubnets) families() map[int]*BridgeSubnet {
	return map[int]*BridgeSubnet{4: &b.IPv4, 6: &b.IPv6}
}

// BridgeSubnets returns the choice of this node.
func (s *Store) BridgeSubnets(ctx context.Context) (out BridgeSubnets, err error) {
	rows, err := s.db.QueryContext(ctx, "SELECT family,subnet,confirmed FROM bridge_subnets")
	if err != nil {
		return out, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var family int
		var subnet string
		var confirmed bool
		if err = rows.Scan(&family, &subnet, &confirmed); err != nil {
			return BridgeSubnets{}, err
		}
		p, err := netip.ParsePrefix(subnet)
		if err != nil || p.Addr().Is4() != (family == 4) {
			return BridgeSubnets{}, fmt.Errorf("store: invalid IPv%d subnet of the halvo network", family)
		}
		*out.families()[family] = BridgeSubnet{Subnet: p, Confirmed: confirmed}
	}
	return out, rows.Err()
}

// SetBridgeSubnets keeps the subnets of b that are set.
func (s *Store) SetBridgeSubnets(ctx context.Context, b BridgeSubnets) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for family, subnet := range b.families() {
		if !subnet.Subnet.IsValid() {
			continue
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO bridge_subnets VALUES (?,?,?) ON CONFLICT(family) DO UPDATE SET subnet=excluded.subnet,confirmed=excluded.confirmed", family, subnet.Subnet.String(), subnet.Confirmed); err != nil {
			return err
		}
	}
	return tx.Commit()
}
