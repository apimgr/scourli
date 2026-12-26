package security

import "fmt"

type sourceGoneError struct {
	status int
	url    string
}

func (e *sourceGoneError) Error() string {
	return fmt.Sprintf("HTTP %d", e.status)
}

type sourceConfigurationError struct {
	status int
	url    string
}

func (e *sourceConfigurationError) Error() string {
	return fmt.Sprintf("HTTP %d: source credentials or method configuration is invalid", e.status)
}

func sourceConfigurationStatus(status int) bool {
	return status == 401 || status == 403 || status == 405
}
