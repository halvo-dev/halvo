package network

// maxCustomName is the contract's bound of CustomNetwork.name.
const maxCustomName = 64

// ValidCustomName checks the form of the name of an operator's Docker network
// (SPEC-0017 D4): 1–64 bytes, [a-zA-Z0-9][a-zA-Z0-9_.-]*. It is not a
// permission; ReservedName and the --custom-network list decide that.
func ValidCustomName(name string) bool {
	if name == "" || len(name) > maxCustomName {
		return false
	}
	for i, r := range name {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !letter && (i == 0 || r != '_' && r != '.' && r != '-') {
			return false
		}
	}
	return true
}

// ReservedName reports a name no server may join as a custom network, whatever
// the operator lists: Docker's own modes and Halvo's networks, whose servers
// have other guards (SPEC-0017 D4). "default" is Docker's name for the mode of
// its default bridge, not of a network. The form container:<id> is no valid
// custom name.
func ReservedName(name string) bool {
	switch name {
	case "host", "none", "default", NetworkName, MacvlanNetworkName:
		return true
	}
	return false
}

// MacvlanNetworkName is the network of the macvlan mode (SPEC-0013 D2).
const MacvlanNetworkName = "halvo-macvlan"
