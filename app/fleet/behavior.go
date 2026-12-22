package fleet

import (
	"fmt"
	"time"

	"EV-Client-Simulator/app/domain/entities"
)

// maxDelay bounds what a configured delay can hold back.
const maxDelay = 10 * time.Minute

// shape applies the delays and failure rates to one of the charger's calls. A
// failed call is simply never sent.
func (c *Charger) shape(call entities.Message) (time.Duration, bool) {
	simulation := c.service.GetSimulationService()
	delays := simulation.GetDelays()

	milliseconds := map[string]int{
		"BootNotification":   delays.BootNotificationDelayMs,
		"Authorize":          delays.AuthorizationDelayMs,
		"StartTransaction":   delays.StartTransactionDelayMs,
		"StopTransaction":    delays.StopTransactionDelayMs,
		"StatusNotification": delays.StatusNotificationDelayMs,
		"Heartbeat":          delays.HeartbeatDelayMs,
		"MeterValues":        delays.MeterValuesDelayMs,
	}[call.Action]

	delay := min(time.Duration(max(milliseconds, 0))*time.Millisecond, maxDelay)
	return delay, simulation.ShouldFail(call.Action)
}

// misbehave applies error injection to an inbound call. It reports whether the
// call was consumed and must not be executed.
func (c *Charger) misbehave(call entities.Message) bool {
	injected := c.service.GetSimulationService().GetInjectedError()
	switch injected {
	case "":
		return false
	case "MessageTimeout":
		fmt.Printf("Charger %s: injected silence for %q\n", c.ID(), call.Action)
	case "MalformedMessage":
		_ = c.client.WriteRaw([]byte(`[3,"` + "truncated"))
	default:
		c.reply(entities.Message{
			Type:             entities.MessageTypeCallError,
			ID:               call.ID,
			ErrorCode:        injected,
			ErrorDescription: "injected by the simulator",
		})
	}
	return true
}

// reply queues an answer to a CSMS call.
func (c *Charger) reply(message entities.Message) {
	select {
	case c.outbound <- message:
	case <-c.done:
	}
}
