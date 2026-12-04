// Package waits holds the closed sets of the desk's words and the fixed
// strings that say them: why a staging env is not current (EnvReason), the
// word its cell draws (EnvWord) and the card's line (EnvLine). Every
// surface that shows them, the factory screen's rows and card and the
// review daemon's records, renders these words and builds no sentence of
// its own for a reason the package names; parameters (shas, logins,
// counts, paths, clocks) fill them. A relative time is drawn from the
// caller's clock at paint time, never stored.
//
// It imports the standard library only, so the screens, both daemons and
// the CLI can all import it.
package waits
