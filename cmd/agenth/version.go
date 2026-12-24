package main

import "runtime/debug"

// version is set by the release build. Any other build takes it from the
// module, as with "go install ...@v1.2.3".
var version = "dev"

func init() {
	info, ok := debug.ReadBuildInfo()
	if version == "dev" && ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		version = info.Main.Version
	}
}
