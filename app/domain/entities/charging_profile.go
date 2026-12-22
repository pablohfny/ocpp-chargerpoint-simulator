package entities

import (
	"errors"
	"math"
)

// ChargingProfile shapes how a charge evolves on one connector. A nil field
// keeps the simulator default. It can be changed while charging.
type ChargingProfile struct {
	PowerKW            *float64 `json:"powerKW,omitempty"`
	StartSoc           *int     `json:"startSoc,omitempty"`
	TargetSoc          *int     `json:"targetSoc,omitempty"`
	PauseAtSoc         *int     `json:"pauseAtSoc,omitempty"`
	MeterIntervalSec   *int     `json:"meterIntervalSec,omitempty"`
	BatteryCapacityKWh *float64 `json:"batteryCapacityKWh,omitempty"`
}

// Merge applies the fields set in patch. A zero power, interval, capacity,
// target or pause point clears that field.
func (p ChargingProfile) Merge(patch ChargingProfile) ChargingProfile {
	if patch.PowerKW != nil {
		p.PowerKW = nonZeroFloat(patch.PowerKW)
	}
	if patch.StartSoc != nil {
		p.StartSoc = patch.StartSoc
	}
	if patch.TargetSoc != nil {
		p.TargetSoc = nonZeroInt(patch.TargetSoc)
	}
	if patch.PauseAtSoc != nil {
		p.PauseAtSoc = nonZeroInt(patch.PauseAtSoc)
	}
	if patch.MeterIntervalSec != nil {
		p.MeterIntervalSec = nonZeroInt(patch.MeterIntervalSec)
	}
	if patch.BatteryCapacityKWh != nil {
		p.BatteryCapacityKWh = nonZeroFloat(patch.BatteryCapacityKWh)
	}
	return p
}

// Validate checks the ranges.
func (p ChargingProfile) Validate() error {
	if !floatIn(p.PowerKW, 0, 1000) {
		return errors.New("powerKW must be between 0 and 1000")
	}
	if !floatIn(p.BatteryCapacityKWh, 0, 2000) {
		return errors.New("batteryCapacityKWh must be between 0 and 2000")
	}
	if !intIn(p.StartSoc, 0, 100) || !intIn(p.TargetSoc, 0, 100) || !intIn(p.PauseAtSoc, 0, 100) {
		return errors.New("startSoc, targetSoc and pauseAtSoc must be between 0 and 100")
	}
	if !intIn(p.MeterIntervalSec, 0, 3600) {
		return errors.New("meterIntervalSec must be between 0 and 3600")
	}
	return nil
}

func floatIn(value *float64, low, high float64) bool {
	return value == nil || (!math.IsNaN(*value) && *value >= low && *value <= high)
}

func intIn(value *int, low, high int) bool {
	return value == nil || (*value >= low && *value <= high)
}

func nonZeroFloat(value *float64) *float64 {
	if *value == 0 {
		return nil
	}
	return value
}

func nonZeroInt(value *int) *int {
	if *value == 0 {
		return nil
	}
	return value
}
