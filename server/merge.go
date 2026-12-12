package main

import (
	"fmt"
	"log"
	"strconv"

	ics "github.com/arran4/golang-ical"
)

// mergeCalendars folds every calendar after the first into the first one and
// returns it. Calendar-level properties (PRODID, X-WR-CALNAME, …) come from
// the first source.
//
// Merging is not a plain concatenation, because of UIDs. Some publishers
// number their events per file: the Amberg-Sulzbach waste calendar publishes
// one file per year, and its UIDs (22012025<n>@amberg-sulzbach.de) restart at
// 1 every year. RFC 5545 treats two VEVENTs with the same UID and no
// RECURRENCE-ID as the same event, so serving both unchanged would make
// clients keep one and drop the other, and de-duplicating by UID would drop a
// whole year. Instead, per later source and per UID:
//
//   - every event of the UID already exists with the same start → the source
//     repeats what an earlier one said, and its copies are dropped;
//   - otherwise the UID collides with a different event → all of this
//     source's events with that UID get one new UID, so a recurring master and
//     its overrides stay together.
//
// A VTIMEZONE whose TZID an earlier source already defined is dropped.
func mergeCalendars(calendars []*ics.Calendar) *ics.Calendar {
	base := calendars[0]

	tzids := map[string]bool{}
	for _, tz := range base.Timezones() {
		tzids[propertyValue(tz.GetProperty(ics.ComponentPropertyTzid))] = true
	}

	uids := map[string]bool{}
	starts := map[string]string{} // uid + RECURRENCE-ID → DTSTART
	remember := func(event *ics.VEvent) {
		uid := propertyValue(event.GetProperty(ics.ComponentPropertyUniqueId))
		uids[uid] = true
		starts[occurrenceKey(event)] = propertyValue(event.GetProperty(ics.ComponentPropertyDtStart))
	}
	for _, event := range base.Events() {
		remember(event)
	}

	for i, calendar := range calendars[1:] {
		sourceNumber := i + 2

		byUID := map[string][]*ics.VEvent{}
		for _, event := range calendar.Events() {
			uid := propertyValue(event.GetProperty(ics.ComponentPropertyUniqueId))
			if uid != "" {
				byUID[uid] = append(byUID[uid], event)
			}
		}

		drop := map[*ics.VEvent]bool{}
		renamed, dropped := 0, 0
		for uid, events := range byUID {
			if !uids[uid] {
				continue
			}
			if allAlreadyKnown(events, starts) {
				for _, event := range events {
					drop[event] = true
				}
				dropped += len(events)
				continue
			}
			newUID := uniqueUID(uid, sourceNumber, uids)
			for _, event := range events {
				event.SetProperty(ics.ComponentPropertyUniqueId, newUID)
			}
			renamed++
		}

		for _, component := range calendar.Components {
			switch c := component.(type) {
			case *ics.VTimezone:
				tzid := propertyValue(c.GetProperty(ics.ComponentPropertyTzid))
				if tzids[tzid] {
					continue
				}
				tzids[tzid] = true
			case *ics.VEvent:
				if drop[c] {
					continue
				}
				remember(c)
			}
			base.Components = append(base.Components, component)
		}

		if renamed > 0 || dropped > 0 {
			log.Printf("Merged source %d: renamed %d colliding UID(s), dropped %d duplicate event(s)", sourceNumber, renamed, dropped)
		}
	}

	return base
}

// allAlreadyKnown reports whether every event is an occurrence an earlier
// source already defined with the same start.
func allAlreadyKnown(events []*ics.VEvent, starts map[string]string) bool {
	for _, event := range events {
		start, ok := starts[occurrenceKey(event)]
		if !ok || start != propertyValue(event.GetProperty(ics.ComponentPropertyDtStart)) {
			return false
		}
	}
	return true
}

// occurrenceKey identifies one component of a series: the UID plus the
// RECURRENCE-ID that an override carries (empty for the master).
func occurrenceKey(event *ics.VEvent) string {
	return propertyValue(event.GetProperty(ics.ComponentPropertyUniqueId)) + "\x00" +
		propertyValue(event.GetProperty(ics.ComponentPropertyRecurrenceId))
}

// uniqueUID derives a UID from uid that no earlier source uses. It depends
// only on the UID and the source's position, so the same request yields the
// same UIDs every time and clients do not see the events as new on each poll.
func uniqueUID(uid string, sourceNumber int, taken map[string]bool) string {
	candidate := uid + "-src" + strconv.Itoa(sourceNumber)
	for n := 2; taken[candidate]; n++ {
		candidate = fmt.Sprintf("%s-src%d-%d", uid, sourceNumber, n)
	}
	return candidate
}

func propertyValue(prop *ics.IANAProperty) string {
	if prop == nil {
		return ""
	}
	return prop.Value
}
