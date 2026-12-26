// Command fleetctl is KARMAX's fleetctl with this fork's extensions.
package main

import (
	_ "example.com/fork/releases"
	"github.com/MelloB1989/karmax/fleet/app/fleetctl"
)

func main() { fleetctl.Main() }
