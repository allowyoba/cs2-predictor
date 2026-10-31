package common

import "time"

// BusinessObserver records aggregate outcomes without entity identifiers.
type BusinessObserver interface {
	RecordBusiness(operation, result string, duration time.Duration, items int)
}
