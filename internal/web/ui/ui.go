// Package ui holds the page layout shared by every printherd page: the
// head, the sidebar (a bottom tab bar on phones) and the split layout of
// the login, 404 and session-expired pages. Both internal/web and
// internal/web/auth parse Layout into their own template sets.
package ui

import _ "embed"

// Layout is the shared template source. It defines:
//
//	pf-head           (title string) the meta tags, icon and stylesheet
//	pf-sidebar        (dot with .Page, .IsAdmin) the sidebar / tab bar
//	pf-split-open     the split layout's left column, up to the logo row
//	pf-split-close    closes it and adds the video panel
//
//go:embed layout.html
var Layout string
