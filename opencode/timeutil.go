// timeutil.go centralises the few time helpers the panel and quota layers need,
// so those files do not each import "time" for one call.
package main

import "time"

func timeNow() time.Time {
	return time.Now().UTC()
}

func timeZero() time.Time {
	return time.Time{}
}

func timeFromUnixMilli(ms int64) time.Time {
	return time.UnixMilli(ms)
}
