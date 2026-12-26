// Command fleetd is KARMAX's fleetd with this fork's extensions.
package main

import (
	_ "example.com/fork/releases"
	"github.com/MelloB1989/karmax/fleet/app/fleetd"
)

func main() { fleetd.Main() }
