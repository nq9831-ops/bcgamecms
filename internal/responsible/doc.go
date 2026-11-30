// Package responsible implements responsible gambling limits, restrictions,
// usage tracking and reminders (CMP-020~028).
//
// The package stores its state in the dedicated responsible schema; schema
// selection is driven by the connection search_path or the configured schema
// name, following the other bcgame modules.
package responsible
