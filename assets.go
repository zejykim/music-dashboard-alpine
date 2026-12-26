package musicdashboard

import "embed"

// StaticFS embeds the static web UI assets as a fallback when no external static directory is provided.
//
//go:embed static
var StaticFS embed.FS

// ThirdPartyLicenses embeds the third-party license notice for /api/system/licenses fallback.
//
//go:embed THIRD_PARTY_LICENSES.md
var ThirdPartyLicenses string
