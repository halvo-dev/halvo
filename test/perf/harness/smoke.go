package harness

// ProfileArtifacts keeps smoke independent of every Pelican fixture, including
// stock eggs. The full lock is still validated before selecting this subset.
func ProfileArtifacts(artifacts []Artifact, p Profile) []Artifact {
	if p.Name != "smoke" {
		return artifacts
	}
	var selected []Artifact
	for _, a := range artifacts {
		switch a.ID {
		case "wings", "panel", "php", "mariadb", "paper-egg", "velocity-egg":
			continue
		default:
			selected = append(selected, a)
		}
	}
	return selected
}
