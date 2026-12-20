//go:build !relay

package main

// The normal client. The relay (Advanced Time Relay) is the same code built
// with -tags relay; see relay.go.

const (
	isRelay     = false
	productName = "Advanced Time Client"
	progName    = "advntp-client"
)

func startRelay(*Agent)        {}
func relayReport() *RelayStats { return nil }

func relaySetChoice([]string) {}
func openRelayFirewall()      {}
func closeRelayFirewall()     {}
