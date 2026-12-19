package cli

import "runtime/debug"

// version is stamped by scripts/build-release.sh through -ldflags "-X".
var version = ""

// Version reports the stamped release version, else the module version Go
// records for `go install ...@vX.Y.Z`, else "dev" for builds without either.
func Version() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
