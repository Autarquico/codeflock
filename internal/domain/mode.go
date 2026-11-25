package domain

// Mode says whether a Run is driven by a person or runs unattended.
type Mode string

// Run modes.
const (
	ModeHeadless    Mode = "headless"
	ModeInteractive Mode = "interactive"
)

// Ownership says how Code Flock treats a component of a harness configuration.
type Ownership string

// Ownership states.
const (
	OwnershipManaged Ownership = "managed"
	OwnershipLocal   Ownership = "local"
	OwnershipMerged  Ownership = "merged"
	OwnershipIgnored Ownership = "ignored"
)
