// Package when writes moments and days as the server writes them for a person.
package when

import (
	"time"

	"github.com/shutthegoatup/prospector/internal/say"
)

var months = map[time.Month]*say.Text{
	time.January: say.New("Jan"), time.February: say.New("Feb"), time.March: say.New("Mar"), time.April: say.New("Apr"),
	time.May: say.New("May"), time.June: say.New("Jun"), time.July: say.New("Jul"), time.August: say.New("Aug"),
	time.September: say.New("Sep"), time.October: say.New("Oct"), time.November: say.New("Nov"), time.December: say.New("Dec"),
}

// At is a moment: "2 Jan 15:04".
func At(t time.Time) say.Sayer {
	return say.Errorf("%d %s %s", t.Day(), months[t.Month()], t.Format("15:04"))
}

// OnDate is a day: "2 Jan 2006".
func OnDate(t time.Time) say.Sayer {
	return say.Errorf("%d %s %d", t.Day(), months[t.Month()], t.Year())
}
