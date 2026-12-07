//go:build windows

// Windows has no system tz database that Go's time package can read, so
// time.LoadLocation("Asia/Shanghai") — the unconditional default for the flip
// timezone in serve — fails there and refuses to start the process. Embedding
// the bundled zoneinfo database makes LoadLocation work on every platform,
// including the Windows nightly smoke test.
//
// The import lives behind a build tag so only the Windows binary carries the
// ~450KB zone data; Linux and macOS already read the host's tz database.
package main

import (
	_ "time/tzdata"
)
