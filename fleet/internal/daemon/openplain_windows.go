package daemon

// openPlain adds nothing on Windows, which has neither flag: a link would be
// followed. No fleetd runs there; fleetctl has this package and never reads
// the token file. If it did, fetchToken would still refuse the file: Go gives
// every file there mode 0666 or 0444, which is not its owner's alone.
const openPlain = 0
