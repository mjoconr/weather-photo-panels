package store

import (
	"fmt"
	"time"
)

// LabelAgeText is the label part of a frame caption: "<Name>", or "<Name> aged <age>"
// when the label has a birth date and the photo was taken on or after it.
//
// Age steps, by calendar days from the birth date to the photo's date (in loc):
//   - photo before birth: "<Name>"
//   - 0 days: "<Name> newborn"
//   - 1..13 days: "<Name> aged N day(s)"
//   - 14..90 days (2..12 weeks): "<Name> aged N weeks"
//   - from 91 days (13 weeks) until 24 completed months: "<Name> aged N months"
//   - from 24 completed months: "<Name> aged N years"
func LabelAgeText(name, birthDate string, takenAt time.Time, loc *time.Location) string {
	if birthDate == "" {
		return name
	}
	if loc == nil {
		loc = time.UTC
	}
	b, err := time.Parse("2006-01-02", birthDate)
	if err != nil {
		return name
	}
	t := takenAt.In(loc)
	birth := time.Date(b.Year(), b.Month(), b.Day(), 0, 0, 0, 0, time.UTC)
	photo := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	if photo.Before(birth) {
		return name
	}
	days := int(photo.Sub(birth).Hours()/24 + 0.5)
	switch {
	case days == 0:
		return name + " newborn"
	case days < 14:
		return fmt.Sprintf("%s aged %d %s", name, days, plural(days, "day"))
	case days < 91:
		w := days / 7
		return fmt.Sprintf("%s aged %d %s", name, w, plural(w, "week"))
	}
	months := completedMonths(birth, photo)
	if months < 24 {
		if months < 3 {
			months = 3 // 91+ days is always about 3 months; guard against calendar quirks
		}
		return fmt.Sprintf("%s aged %d %s", name, months, plural(months, "month"))
	}
	years := months / 12
	return fmt.Sprintf("%s aged %d %s", name, years, plural(years, "year"))
}

func plural(n int, unit string) string {
	if n == 1 {
		return unit
	}
	return unit + "s"
}

// completedMonths counts whole calendar months from a to b (both UTC midnights, b >= a).
// A month completes on the same day of the month, or on the last day of a shorter month
// (born 31 Jan: one month old on 28/29 Feb).
func completedMonths(a, b time.Time) int {
	months := (b.Year()-a.Year())*12 + int(b.Month()-a.Month())
	if months > 0 && b.Before(addMonthsClamped(a, months)) {
		months--
	}
	return months
}

func addMonthsClamped(a time.Time, n int) time.Time {
	y, m := a.Year(), int(a.Month())-1+n
	y += m / 12
	m = m % 12
	first := time.Date(y, time.Month(m+1), 1, 0, 0, 0, 0, time.UTC)
	last := first.AddDate(0, 1, -1).Day()
	d := a.Day()
	if d > last {
		d = last
	}
	return time.Date(y, time.Month(m+1), d, 0, 0, 0, 0, time.UTC)
}
