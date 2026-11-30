package collect

import "time"

// nowTime is the time type returned by Env.Now. It exists so tests can pin the clock.
type nowTime = time.Time
