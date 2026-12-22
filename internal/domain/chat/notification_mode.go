package chat

type NotificationMode int16

const (
	NotifyStandard NotificationMode = iota
	NotifyDetailed
	NotifyCompact
	NotifyMinimal
)

func (m NotificationMode) Valid() bool   { return m >= NotifyStandard && m <= NotifyMinimal }
func (m NotificationMode) Grouped() bool { return m == NotifyCompact || m == NotifyMinimal }
