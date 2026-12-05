package main

// trayOptions is what the notification-area icon needs from the server.
type trayOptions struct {
	// URL returns the web page's address on this machine. It is asked each
	// time, because Settings can move the port.
	URL func() string
	// SetupURL returns the web page's address with the setup code while
	// setup is needed, else "".
	SetupURL func() string
	// LogFile is benchhub.log, or empty when there is none.
	LogFile string
	// Quit stops benchhub.
	Quit func()
}

// setupURL is o.SetupURL(), or "" when there is none.
func setupURL(o trayOptions) string {
	if o.SetupURL == nil {
		return ""
	}
	return o.SetupURL()
}
