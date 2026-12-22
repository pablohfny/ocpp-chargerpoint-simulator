package entities

type ChargerStation struct {
	ID            string          `json:"id"`
	ChargerPoints []*ChargerPoint `json:"charger_points"`
	Status        string          `json:"status"`
}

// DefaultConnectors is the connector count of a charger unless told otherwise.
const DefaultConnectors = 2

func NewChargerStation(id string) ChargerStation {
	return NewChargerStationWithConnectors(id, DefaultConnectors)
}

// NewChargerStationWithConnectors builds a station with connectors 1..count.
func NewChargerStationWithConnectors(id string, count int) ChargerStation {
	points := make([]*ChargerPoint, count)
	for i := range points {
		points[i] = NewChargerPoint(i + 1)
	}
	return ChargerStation{ID: id, ChargerPoints: points, Status: "ONLINE"}
}

func (station *ChargerStation) GetPoint(connectorId int) *ChargerPoint {
	for _, point := range station.ChargerPoints {
		if point.ID == connectorId {
			return point
		}
	}
	return nil
}

func (station *ChargerStation) GetPointByTransaction(transactionId int) *ChargerPoint {
	for _, point := range station.ChargerPoints {
		if transactionId > 0 && point.Transaction() == transactionId {
			return point
		}
	}
	return nil
}

func (station *ChargerStation) Authorize(isAuthorized bool) error {
	return nil
}

// GetPointByReservation finds a connector by reservation ID
func (station *ChargerStation) GetPointByReservation(reservationId int) *ChargerPoint {
	for _, point := range station.ChargerPoints {
		if reservationId > 0 && point.Snapshot().ReservationID == reservationId {
			return point
		}
	}
	return nil
}

// GetAllPoints returns all charger points
func (station *ChargerStation) GetAllPoints() []*ChargerPoint {
	return station.ChargerPoints
}

// GetActiveTransactions returns all points with active transactions
func (station *ChargerStation) GetActiveTransactions() []*ChargerPoint {
	active := make([]*ChargerPoint, 0)
	for _, point := range station.ChargerPoints {
		if point.Transaction() != 0 {
			active = append(active, point)
		}
	}
	return active
}

// Reset performs a station reset
func (station *ChargerStation) Reset(resetType ResetType) error {
	for _, point := range station.ChargerPoints {
		if resetType == ResetTypeHard {
			// Hard reset stops everything immediately
			point.Shutdown()
			point.SetStatus(StatusAvailable)
		} else if point.Transaction() == 0 {
			// Soft reset waits for transactions to complete
			point.SetStatus(StatusAvailable)
		}
	}
	return nil
}
