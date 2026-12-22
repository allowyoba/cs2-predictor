package competition

type PointsMode string

const (
	PointsCurrent  PointsMode = "current"
	PointsDistance PointsMode = "distance"
	PointsSeries   PointsMode = "series"
	PointsExact    PointsMode = "exact"
)

func (m PointsMode) Valid() bool {
	return m == PointsCurrent || m == PointsDistance || m == PointsExact || m == PointsSeries
}

func (m PointsMode) ExactAward(format SeriesFormat) int {
	if m == PointsSeries && format.Kind == BestOf {
		switch format.Size {
		case 1:
			return 2
		case 3, 5:
			return format.Size
		}
	}
	return format.ExactPoints()
}
