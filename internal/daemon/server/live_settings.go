package server

func (o ResourceOptions) burst() bool { return o.Burst != nil && o.Burst() }

// installer are the memory and the time zone of a new installer container.
func (o EggOptions) installer() (memory uint64, timezone string) {
	if o.Installer == nil {
		return 0, ""
	}
	return o.Installer()
}
