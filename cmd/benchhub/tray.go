package main

// trayOptions is what the notification-area icon needs from the server.
type trayOptions struct {
	// URL returns the web page's address on this machine. It is asked each
	// time, because Settings can move the port.
	URL func() string
	// LogFile is benchhub.log, or empty when there is none.
	LogFile string
	// Quit stops benchhub.
	Quit func()
}
