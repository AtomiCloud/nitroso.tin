package safelog

import "testing"

func TestRefusal(t *testing.T) {
	for in, want := range map[string]string{
		// needed to understand the race for a seat: unchanged
		"You have exceeded maximum booking session. Please complete your pending bookings. (3)": "You have exceeded maximum booking session. Please complete your pending bookings. (3)",
		"Not enough seat for onward trip.":                                                   "Not enough seat for onward trip.",
		`Not allow multiple login. Please use "Forget Password" if you are unable to login.`: "Not allow multiple login. Please use *** *** if you are unable to login.",
		// personal parts
		"Duplicated passport number for onward trip : A1234567.": "Duplicated passport number for onward trip: ***",
		"Duplicated passport number A1234567 for onward trip.":   "Duplicated passport number *** for onward trip.",
		"Passenger Tan Ah Kow has a booking.":                    "Passenger *** *** *** has a booking.",
		"Passenger TAN AH KOW already booked.":                   "Passenger *** *** *** already booked.",
		"Tan has a booking.":                                     "*** has a booking.",
		"Please ask kim@example.com or 91234567.":                "Please ask *** or ***",
		"Booking not found. Lim is unknown.":                     "Booking not found. *** is unknown.",
		"":                                                       "",
	} {
		if got := Refusal(in); got != want {
			t.Errorf("%q\n got %q\nwant %q", in, got, want)
		}
	}
	if got := Refusals([]string{"a", "x : y"}); len(got) != 2 || got[1] != "x: ***" {
		t.Errorf("Refusals = %q", got)
	}
}
