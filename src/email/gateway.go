package email

var defaultGatewayLookup = platformDefaultGateway

// getDefaultGateway returns the actual default-route next hop when the current
// platform exposes it. An unavailable route never produces a guessed address.
func getDefaultGateway() string {
	address, err := defaultGatewayLookup()
	if err != nil || !address.IsValid() || address.IsUnspecified() || address.IsLoopback() {
		return ""
	}
	return address.String()
}
