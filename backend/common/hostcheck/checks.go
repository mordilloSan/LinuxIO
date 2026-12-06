package hostcheck

// All are the watched conditions, in the order they run.
func All() []Check {
	return []Check{Swap, Filesystem, MD, Units, Smart, Temperature, NTP, Certificate, SSHLogins, Release}
}
