package factories

import (
	"EV-Client-Simulator/app/domain/entities"
	"strconv"
	"time"
)

// Reading contexts of a sampled value.
const (
	ContextPeriodic = "Sample.Periodic"
	ContextTrigger  = "Trigger"
)

// MeterReading is one sample of a connector.
type MeterReading struct {
	EnergyWh float64
	Soc      int16
	// PowerW is omitted when nil.
	PowerW  *float64
	Context string
}

// CreateMeterValuesCall builds an OCPP 1.6 MeterValues.req.
func CreateMeterValuesCall(connectorId int, transactionId int, reading MeterReading) entities.Message {
	sample := func(value, measurand, unit, location string) map[string]any {
		return map[string]any{
			"value":     value,
			"measurand": measurand,
			"unit":      unit,
			"context":   reading.Context,
			"location":  location,
		}
	}
	number := func(value float64) string { return strconv.FormatFloat(value, 'f', -1, 64) }

	samples := []map[string]any{
		sample(number(reading.EnergyWh), "Energy.Active.Import.Register", "Wh", "Outlet"),
		sample(strconv.Itoa(int(reading.Soc)), "SoC", "Percent", "EV"),
	}
	if reading.PowerW != nil {
		samples = append(samples, sample(number(*reading.PowerW), "Power.Active.Import", "W", "Outlet"))
	}

	return CreateCallMessage("MeterValues", map[string]any{
		"connectorId":   connectorId,
		"transactionId": transactionId,
		"meterValue": []map[string]any{{
			"timestamp":    time.Now().UTC().Format(time.RFC3339Nano),
			"sampledValue": samples,
		}},
	}, connectorId)
}
