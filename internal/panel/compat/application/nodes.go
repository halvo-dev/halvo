package application

import (
	"cmp"
	"context"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/identity"
	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/nodesettings"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
	"github.com/halvo/halvo/internal/shared/daemonsettings"
	"github.com/halvo/halvo/internal/shared/ids"
)

// What a node answers where Halvo has no value of its own (SPEC-0016 D31).
const (
	daemonBase   = "/var/lib/halvod"
	noUploadCap  = nodesettings.MaxUploadLimitMiB // the node adds no limit
	httpsPort    = 443
	httpPort     = 80
	mebibyteBits = 20
)

// ListNodes is A09.
func (h *Handler) ListNodes(ctx context.Context, call *core.Call) (core.Reply, error) {
	all, err := h.allNodes(ctx, call)
	if err != nil {
		return core.Reply{}, err
	}
	matching, uuids := make([]string, 0, len(all)), make(map[string]string, len(all))
	for id, n := range all {
		if uuids[id], err = identity.UUID(id); err != nil {
			return core.Reply{}, err
		}
		address := addressOf(n.PublicURL)
		if partial(call, "uuid", uuids[id]) && partial(call, "name", n.Name) && partial(call, "fqdn", address.host) &&
			partial(call, "daemon_token_id", "") { // Halvo has no such token
			matching = append(matching, id)
		}
	}
	numbers, err := h.Identity.Assign(ctx, identity.Node, matching...)
	if err != nil {
		return core.Reply{}, err
	}
	// The capacity is only read of every node to sort by it.
	views := map[string]servers.NodeView{}
	if slices.ContainsFunc(call.Query.Sort, func(k core.SortKey) bool { return k.Name == "memory" || k.Name == "disk" }) {
		for _, id := range matching {
			if views[id], err = h.Servers.AdminNodeView(ctx, call.Subject, id); err != nil {
				return core.Reply{}, err
			}
		}
	}
	by := func(value func(id string) int64) func(a, b string) int {
		return func(a, b string) int { return cmp.Compare(value(a), value(b)) }
	}
	page, meta, err := core.Paginate(ctx, call, matching, func(id string) int64 { return numbers[id].Number }, map[string]func(a, b string) int{
		"id":     by(func(id string) int64 { return numbers[id].Number }),
		"uuid":   func(a, b string) int { return cmp.Compare(uuids[a], uuids[b]) },
		"memory": by(func(id string) int64 { return views[id].Resources.MemoryMiB() }),
		"disk":   by(func(id string) int64 { return diskMiB(views[id]) }),
	})
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationNodes(ctx, call, call.Query.Include, page)
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{Body: compat.ApplicationNodePage{Data: inOrder(items, page), Meta: meta}}, nil
}

// ListDeployableNodes is A10. Several locations or tags mean any of them,
// while a native request means all.
func (h *Handler) ListDeployableNodes(ctx context.Context, call *core.Call) (core.Reply, error) {
	memory, _ := call.Query.Integer("memory")
	disk, _ := call.Query.Integer("disk")
	cpu, _ := call.Query.Integer("cpu")
	anyOf := call.Query.Texts("tags")
	if numbers := call.Query.Integers("location_ids"); len(numbers) > 0 {
		found, err := h.Identity.NativeIDs(ctx, identity.Location, numbers...)
		if err != nil {
			return core.Reply{}, err
		}
		anyOf = []string{noTag} // an unknown location has no node
		for _, tag := range found {
			anyOf = append(anyOf, tag)
		}
	}
	tags, err := h.Servers.AdminNodeTags(ctx, call.Subject)
	if err != nil {
		return core.Reply{}, err
	}
	fits, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]string, string, error) {
		page, err := h.Servers.AdminDeployableNodes(ctx, call.Subject, servers.DeployableFilter{
			MemoryMiB: narrow(memory), DiskMiB: narrow(disk), CPUPercent: narrow(cpu), After: cursor, Limit: nativePage,
		})
		var out []string
		for _, n := range page {
			if len(anyOf) == 0 || slices.ContainsFunc(locationTags(tags[n.ID]), func(t string) bool { return slices.Contains(anyOf, t) }) {
				out = append(out, n.ID)
			}
		}
		if err != nil || len(page) < nativePage {
			return out, "", err
		}
		return out, page[len(page)-1].ID, nil
	})
	if err != nil {
		return core.Reply{}, err
	}
	items, err := h.applicationNodes(ctx, call, call.Query.Include, fits)
	if err != nil {
		return core.Reply{}, err
	}
	list, err := pick(call, items, fits, nodeNumber)
	return core.Reply{Body: compat.ApplicationNodeList{Data: list}}, err
}

// noTag is no tag that a node can have.
const noTag = "\x00"

func nodeNumber(n compat.ApplicationNodeItem) int64 { return n.Attributes.ID }

// GetNode is A11.
func (h *Handler) GetNode(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Node, "node")
	if err != nil {
		return core.Reply{}, err
	}
	node, err := h.node(ctx, call, call.Query.Include, id)
	return core.Reply{Body: node}, err
}

// CreateNode is A13. A node that no daemon has joined yet has no capacity, no
// SFTP port and no upload limit: these values of the request are accepted and
// not stored.
func (h *Handler) CreateNode(ctx context.Context, call *core.Call) (core.Reply, error) {
	// A location that the key does not see answers like none, so a key that
	// may not create a node gets its 403 first.
	if err := h.Servers.MayCreateNode(ctx, call.Subject); err != nil {
		return core.Reply{}, err
	}
	var tags []string
	var failure error
	in, err := core.Decode(call, func(in compat.NodeRequest) []core.Invalid {
		invalid := nodeRules(in)
		var wrong []core.Invalid
		if tags, wrong, failure = h.requestedTags(ctx, call, in, nil); wrong != nil {
			invalid = append(invalid, wrong...)
		}
		return invalid
	})
	if err = firstError(failure, err); err != nil {
		return core.Reply{}, err
	}
	node, _, err := h.Servers.CreateNode(ctx, call.Subject, in.Name.Value, publicURL(in), nodeProfile(in))
	if err != nil {
		return core.Reply{}, core.RefuseField(err, nodeFields(in))
	}
	update := nodeSettings(in, tags)
	if _, err := h.Servers.UpdateNodeSettings(ctx, call.Subject, node.ID, update); err != nil {
		return core.Reply{}, core.RefuseField(err, nodeFields(in))
	}
	item, err := h.node(ctx, call, call.Query.Include, node.ID)
	if err != nil {
		return core.Reply{}, err
	}
	meta, err := h.resource(ctx, call, item.Attributes.ID)
	return core.Reply{Body: compat.ApplicationNodeCreated{Attributes: item.Attributes, Meta: meta}}, err
}

// UpdateNode is A14. A refused request changes nothing.
func (h *Handler) UpdateNode(ctx context.Context, call *core.Call) (core.Reply, error) {
	id, err := h.nativeID(ctx, call, identity.Node, "node")
	if err != nil {
		return core.Reply{}, err
	}
	node, err := h.Servers.AdminNode(ctx, call.Subject, id)
	if err != nil {
		return core.Reply{}, err
	}
	current, err := h.node(ctx, call, call.Query.Include.None(), id)
	if err != nil {
		return core.Reply{}, err
	}
	all, err := h.Servers.AdminNodeTags(ctx, call.Subject)
	if err != nil {
		return core.Reply{}, err
	}
	var tags []string
	var failure error
	in, err := core.Decode(call, func(in compat.NodeRequest) []core.Invalid {
		invalid := append(nodeRules(in), fixedNodeFields(node, in)...)
		var wrong []core.Invalid
		if tags, wrong, failure = h.requestedTags(ctx, call, in, all[id]); wrong != nil {
			invalid = append(invalid, wrong...)
		}
		return invalid
	})
	if err = firstError(failure, err); err != nil {
		return core.Reply{}, err
	}
	update := nodeSettings(in, tags)
	update.Profile = nodeProfile(in)
	if port, sent := in.DaemonSFTP.Get(); sent && port != current.Attributes.DaemonSFTP {
		if update.Daemon, err = h.movedSFTP(ctx, call, id, port); err != nil {
			return core.Reply{}, err
		}
	}
	if size, sent := in.UploadSize.Get(); sent && size != current.Attributes.UploadSize {
		update.UploadSFTP.UploadLimitMiB = new(narrow(size))
	}
	if _, err := h.Servers.UpdateNodeSettings(ctx, call.Subject, id, update); err != nil {
		return core.Reply{}, core.RefuseField(err, nodeFields(in))
	}
	item, err := h.node(ctx, call, call.Query.Include, id)
	return core.Reply{Body: item}, err
}

// fixedNodeFields refuses another name or address of a node, which nothing in
// Halvo can change yet. TASK-0704 replaces it by the change.
func fixedNodeFields(node infra.Node, in compat.NodeRequest) []core.Invalid {
	address := addressOf(node.PublicURL)
	var out []core.Invalid
	refuse := func(field string, changed bool) {
		if changed {
			out = append(out, core.Invalid{Field: field, Rule: "unchangeable", Detail: "The " + strings.ReplaceAll(field, "_", " ") + " of a node cannot be changed."})
		}
	}
	refuse("name", in.Name.Value != node.Name)
	refuse("fqdn", !strings.EqualFold(in.FQDN.Value, address.host))
	refuse("scheme", in.Scheme.Value != address.scheme)
	refuse("daemon_listen", in.DaemonListen.Value != address.port)
	connect, sent := in.DaemonConnect.Get()
	refuse("daemon_connect", sent && connect != address.port)
	return out
}

// movedSFTP is the change of the SFTP port of a node. It keeps the address
// that the SFTP server listens on.
func (h *Handler) movedSFTP(ctx context.Context, call *core.Call, node string, port int64) (*nodesettings.DaemonUpdate, error) {
	view, err := h.Servers.AdminNodeDaemonSettings(ctx, call.Subject, node)
	if err != nil {
		return nil, err
	}
	host, _, _ := net.SplitHostPort(sftpListen(view))
	listen := net.JoinHostPort(host, strconv.FormatInt(port, 10))
	return &nodesettings.DaemonUpdate{Values: daemonsettings.Settings{SFTPListen: &listen}, Fields: []string{daemonsettings.SFTPListen}}, nil
}

// sftpListen is the address of the SFTP server: the one that the panel asked
// for, or else the one that the node reported.
func sftpListen(view nodesettings.DaemonView) string {
	if view.Configured.SFTPListen != nil {
		return *view.Configured.SFTPListen
	}
	for _, row := range view.Effective {
		if row.Name == daemonsettings.SFTPListen && row.Value != nil {
			return *row.Value
		}
	}
	return daemonsettings.DefaultSFTPListen
}

// nodeRules are the bounds of Halvo that the contract does not have.
func nodeRules(in compat.NodeRequest) []core.Invalid {
	var out []core.Invalid
	for field, v := range map[string]compat.Optional[int64]{
		"memory_overallocate": in.MemoryOverallocate, "disk_overallocate": in.DiskOverallocate, "cpu_overallocate": in.CPUOverallocate,
	} {
		if value, ok := v.Get(); ok && (value < 0 || value > infra.MaxOverallocationPercent) {
			name := strings.ReplaceAll(field, "_", " ")
			out = append(out, core.Invalid{Field: field, Rule: "between", Detail: "The " + name + " must be between 0 and " + strconv.Itoa(infra.MaxOverallocationPercent) + "."})
		}
	}
	return out
}

// nodeProfile are the fields of a request that the native profile has. An
// empty description and an empty alias remove what is there.
func nodeProfile(in compat.NodeRequest) infra.NodeProfileUpdate {
	var out infra.NodeProfileUpdate
	if in.Description.Set {
		out.Description = &in.Description.Value
	}
	if in.DaemonSFTPAlias.Set {
		out.SftpAlias = &in.DaemonSFTPAlias.Value
	}
	if public, ok := in.Public.Get(); ok {
		out.Public = &public
	}
	out.CPUCapacityPercent, out.CPUOverallocationPercent = narrowed(in.CPU), narrowed(in.CPUOverallocate)
	return out
}

// nodeSettings are the fields of a request that the native settings have.
func nodeSettings(in compat.NodeRequest, tags []string) servers.SettingsUpdate {
	out := servers.SettingsUpdate{MemoryOverallocationPercent: narrowed(in.MemoryOverallocate), DiskOverallocationPercent: narrowed(in.DiskOverallocate)}
	if tags != nil {
		out.Tags = &tags
	}
	if on, ok := in.MaintenanceMode.Get(); ok {
		out.MaintenanceMode = &on
	}
	return out
}

// nodeFields names the field of a request for each field of a native refusal.
func nodeFields(in compat.NodeRequest) map[string]string {
	address, tags := "fqdn", "tags"
	if in.Scheme.Value == "http" { // refused outside of a development panel
		address = "scheme"
	}
	if in.LocationID.Set {
		tags = "location_id"
	}
	return map[string]string{
		"/public_url": address, "/tags": tags, "/sftp_alias": "daemon_sftp_alias", "/cpu_capacity_percent": "cpu", "/cpu_overallocation_percent": "cpu_overallocate",
		"/memory_overallocation_percent": "memory_overallocate", "/disk_overallocation_percent": "disk_overallocate",
		"/" + nodesettings.UploadLimitField: "upload_size", "/" + daemonsettings.SFTPListen: "daemon_sftp",
	}
}

// requestedTags returns the tags that a request gives a node with the tags
// current, or nil when it does not change them. A location replaces the tag
// that the node had its location from (D31).
func (h *Handler) requestedTags(ctx context.Context, call *core.Call, in compat.NodeRequest, current []string) ([]string, []core.Invalid, error) {
	if sent, ok := in.Tags.Get(); ok {
		tags := make([]string, len(sent))
		for i, t := range sent {
			if tags[i] = strings.ToLower(t); !infra.ValidTag(tags[i]) {
				return nil, []core.Invalid{invalidText("tags." + strconv.Itoa(i))}, nil
			}
		}
		// Unlike natively, one can be in the list twice.
		out, bad := infra.NormalizeTags(distinct(tags), infra.MaxNodeTags)
		if bad != -2 {
			return nil, []core.Invalid{{Field: "tags", Rule: "max", Detail: "A node can have at most " + strconv.Itoa(infra.MaxNodeTags) + " tags."}}, nil
		}
		return out, nil, nil
	}
	number, ok := in.LocationID.Get()
	if !ok {
		return nil, nil, nil
	}
	catalog, err := h.locationCatalog(ctx, call)
	if err != nil {
		return nil, nil, err
	}
	wanted, ok := catalog.tagOf(number)
	old, _, _ := identity.Lowest(catalog.numbers, locationTags(current))
	switch {
	case ok && wanted == old:
		return nil, nil, nil
	case !ok || wanted == identity.Untagged && len(current) > 0:
		return nil, []core.Invalid{unknownNumber("location_id")}, nil
	case wanted == identity.Untagged:
		return nil, nil, nil
	}
	tags := slices.DeleteFunc(slices.Clone(current), func(t string) bool { return t == old })
	return distinct(append(tags, wanted)), nil, nil // one for another: not more than before
}

// invalidText refuses a text that no field of Halvo can have, such as one with
// a control character.
func invalidText(field string) core.Invalid {
	return core.Invalid{Field: field, Rule: "regex", Detail: "The " + strings.ReplaceAll(field, "_", " ") + " format is invalid."}
}

// node returns one node.
func (h *Handler) node(ctx context.Context, call *core.Call, next core.Includes, id string) (compat.ApplicationNodeItem, error) {
	items, err := h.applicationNodes(ctx, call, next, []string{id})
	if err != nil {
		return compat.ApplicationNodeItem{}, err
	}
	item, ok := items[id]
	if !ok {
		return compat.ApplicationNodeItem{}, errNotFound
	}
	return item, nil
}

// allNodes are the nodes that the key may read.
func (h *Handler) allNodes(ctx context.Context, call *core.Call) (map[string]infra.Node, error) {
	list, err := core.Walk(ctx, func(ctx context.Context, cursor string) ([]infra.Node, string, error) {
		page, err := h.Servers.AdminNodes(ctx, call.Subject, servers.NodeFilter{After: cursor, Limit: nativePage})
		if err != nil || len(page) < nativePage {
			return page, "", err
		}
		return page, page[len(page)-1].ID, nil
	})
	out := make(map[string]infra.Node, len(list))
	for _, n := range list {
		out[n.ID] = n
	}
	return out, err
}

// applicationNodes returns nodes by their native ID (see
// handler_related_servers.go).
func (h *Handler) applicationNodes(ctx context.Context, call *core.Call, next core.Includes, nativeIDs []string) (map[string]compat.ApplicationNodeItem, error) {
	wanted := distinct(nativeIDs)
	if len(wanted) == 0 {
		return map[string]compat.ApplicationNodeItem{}, nil
	}
	natives := map[string]infra.Node{}
	if len(wanted) == 1 {
		n, err := h.Servers.AdminNode(ctx, call.Subject, wanted[0])
		switch {
		case problem.CodeOf(err) == apierrors.NotFound:
			return map[string]compat.ApplicationNodeItem{}, nil
		case err != nil:
			return nil, err
		}
		natives[n.ID] = n
	} else {
		all, err := h.allNodes(ctx, call)
		if err != nil {
			return nil, err
		}
		for _, id := range wanted {
			if n, ok := all[id]; ok {
				natives[id] = n
			}
		}
	}
	numbers, err := h.Identity.Assign(ctx, identity.Node, keys(natives)...)
	if err != nil {
		return nil, err
	}
	tags, err := h.Servers.AdminNodeTags(ctx, call.Subject)
	if err != nil {
		return nil, err
	}
	var used []string
	for id := range natives {
		used = append(used, locationTags(tags[id])...)
	}
	locations := map[string]identity.ID{}
	if call.Dialect == compat.Pterodactyl {
		if locations, err = h.Identity.Assign(ctx, identity.Location, used...); err != nil {
			return nil, err
		}
	}
	locationItems := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationLocationItem, error) {
		return h.applicationLocations(ctx, call, next, used)
	})
	allocations := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationAllocationList, error) {
		return h.allocationsOfNodes(ctx, call, next, keys(natives))
	})
	serversOf := once(func(ctx context.Context, next core.Includes) (map[string]compat.ApplicationServerList, error) {
		return h.serversOfNodes(ctx, call, next, keys(natives))
	})
	out := make(map[string]compat.ApplicationNodeItem, len(natives))
	for id, n := range natives {
		node, err := h.nodeAttributes(ctx, call, n)
		if err != nil {
			return nil, err
		}
		location, locationID, _ := identity.Lowest(locations, locationTags(tags[id]))
		node.ID, node.LocationID, node.Tags = numbers[id].Number, locationID.Number, orEmpty(tags[id])

		var rel compat.ApplicationNodeRelationships
		if rel.Allocations, err = core.Relate(ctx, next, "allocations", one(allocations, id)); err != nil {
			return nil, err
		}
		if rel.Location, err = core.Relate(ctx, next, "location", one(locationItems, location)); err != nil {
			return nil, err
		}
		if rel.Servers, err = core.Relate(ctx, next, "servers", one(serversOf, id)); err != nil {
			return nil, err
		}
		if rel != (compat.ApplicationNodeRelationships{}) {
			node.Relationships = &rel
		}
		out[id] = compat.ApplicationNodeItem{Attributes: node}
	}
	return out, nil
}

// nodeAttributes are the values of a node without its numbers and its tags
// (D31).
func (h *Handler) nodeAttributes(ctx context.Context, call *core.Call, n infra.Node) (compat.ApplicationNode, error) {
	view, err := h.Servers.AdminNodeView(ctx, call.Subject, n.ID)
	if err != nil {
		return compat.ApplicationNode{}, err
	}
	daemon, err := h.Servers.AdminNodeDaemonSettings(ctx, call.Subject, n.ID)
	if err != nil {
		return compat.ApplicationNode{}, err
	}
	uuid, err := identity.UUID(n.ID)
	if err != nil {
		return compat.ApplicationNode{}, err
	}
	created, err := createdAt(ids.Node, n.ID)
	if err != nil {
		return compat.ApplicationNode{}, err
	}
	address, settings := addressOf(n.PublicURL), view.Resources.Settings
	upload := int64(view.UploadSFTP.UploadLimitMiB)
	if upload == 0 {
		upload = noUploadCap
	}
	return compat.ApplicationNode{
		UUID: uuid, Name: n.Name, Public: n.Profile.Public, Description: n.Profile.Description,
		FQDN: address.host, Scheme: address.scheme, DaemonListen: address.port, DaemonConnect: address.port,
		MaintenanceMode: view.MaintenanceMode,
		Memory:          view.Resources.MemoryMiB(), MemoryOverallocate: int64(settings.MemoryOverallocationPercent),
		Disk: diskMiB(view), DiskOverallocate: int64(settings.DiskOverallocationPercent),
		CPU: int64(n.Profile.CPUCapacityPercent), CPUOverallocate: int64(n.Profile.CPUOverallocationPercent),
		UploadSize: upload, DaemonSFTP: sftpPort(n, daemon), DaemonSFTPAlias: n.Profile.SftpAlias, DaemonBase: daemonBase,
		AllocatedResources: compat.NodeAllocatedResources{
			Memory: view.Allocation.MemoryAllocatedMiB, Disk: view.Allocation.DiskAllocatedBytes >> mebibyteBits, CPU: view.Allocation.CPUAllocatedPercent,
		},
		CreatedAt: created, UpdatedAt: created,
	}, nil
}

// sftpPort is the port that the panel asked for, or else the one that the node
// reported.
func sftpPort(n infra.Node, view nodesettings.DaemonView) int64 {
	if view.Configured.SFTPListen == nil && n.SftpPort != nil {
		return int64(*n.SftpPort)
	}
	_, text, _ := net.SplitHostPort(sftpListen(view))
	port, err := strconv.ParseInt(text, 10, 32)
	if err != nil {
		return 0
	}
	return port
}

func diskMiB(view servers.NodeView) int64 {
	if view.Usage == nil {
		return 0
	}
	return view.Usage.DataCapacityBytes >> mebibyteBits
}

// serversOfNodes are the servers of each node that the key may read.
func (h *Handler) serversOfNodes(ctx context.Context, call *core.Call, next core.Includes, nodes []string) (map[string]compat.ApplicationServerList, error) {
	groups := make(map[string][]string, len(nodes))
	for _, id := range nodes {
		list, err := h.serverIDs(ctx, call, servers.AdminListFilter{NodeID: &id})
		if err != nil {
			return nil, err
		}
		groups[id] = list
	}
	return h.serverLists(ctx, call, next, groups)
}

// address are the parts of the public address of a node.
type address struct {
	scheme, host string
	port         int64
}

func addressOf(publicURL string) address {
	u, err := url.Parse(publicURL)
	if err != nil { // the panel stores no such address
		return address{}
	}
	out := address{scheme: u.Scheme, host: u.Hostname(), port: httpsPort}
	if u.Scheme == "http" {
		out.port = httpPort
	}
	if port, err := strconv.ParseInt(u.Port(), 10, 32); err == nil {
		out.port = port
	}
	return out
}

// publicURL is the address in a request. The native service checks it.
func publicURL(in compat.NodeRequest) string {
	u := url.URL{Scheme: in.Scheme.Value, Host: in.FQDN.Value}
	if port := in.DaemonListen.Value; port != httpsPort || in.Scheme.Value != "https" {
		u.Host = net.JoinHostPort(in.FQDN.Value, strconv.FormatInt(port, 10))
	}
	return u.String()
}
