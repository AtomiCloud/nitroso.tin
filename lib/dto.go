package lib

import "time"

// RecoverDto is a recovery work item for a booking whose KTMB purchase hit a
// conflict (duplicate passport) or whose captured ticket could not be reported
// back to zinc. Pushed by the buyer onto the recover queue, drained by the
// recoverer. BookingNo/TicketNo are set only when the KTMB purchase is known
// to have succeeded — the recoverer can then force-complete without scanning.
type RecoverDto struct {
	BookingId      string `json:"bookingId"`
	Direction      string `json:"direction"`
	Date           string `json:"date"`
	Time           string `json:"time"`
	FullName       string `json:"fullName"`
	Gender         string `json:"gender"`
	PassportExpiry string `json:"passportExpiry"`
	PassportNumber string `json:"passportNumber"`
	BookingNo      string `json:"bookingNo"`
	TicketNo       string `json:"ticketNo"`
	Attempts       int    `json:"attempts"`
	// PaymentStartedAt is set when KTMB may have been paid for this attempt but
	// gave no clear answer. The ticket list can lag, so "no ticket" only counts
	// some time after it.
	PaymentStartedAt *time.Time `json:"paymentStartedAt,omitempty"`
	// PaymentStamped means zinc holds that same time for the booking, so an item
	// of an attempt that was settled since can be told apart
	PaymentStamped bool `json:"paymentStamped,omitempty"`
	// PaymentConfirmed means KTMB accepted the payment: if no ticket turns up,
	// a human must look, never another purchase
	PaymentConfirmed bool `json:"paymentConfirmed,omitempty"`
}
