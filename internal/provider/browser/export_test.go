package browser

import "time"

// SetDeliveryBounds sets the time a delivery's read and its listing may take and the rows it keeps track of, and answers
// what undoes it.
func SetDeliveryBounds(all, list time.Duration, rows int) func() {
	a, b, c := duetDeliveryTime, duetDeliveryScanTime, duetDeliveryTrace
	duetDeliveryTime, duetDeliveryScanTime, duetDeliveryTrace = all, list, rows
	return func() { duetDeliveryTime, duetDeliveryScanTime, duetDeliveryTrace = a, b, c }
}
