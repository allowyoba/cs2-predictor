package competition

type PointsMode string

const (
	PointsCurrent  PointsMode = "current"
	PointsDistance PointsMode = "distance"
	PointsExact    PointsMode = "exact"
)

func (m PointsMode) Valid() bool {
	return m == PointsCurrent || m == PointsDistance || m == PointsExact
}
