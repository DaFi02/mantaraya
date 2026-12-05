package web

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"finance-agent/internal/agent"
)

// Geometry of the activity SVG, in user units of its viewBox. The template only
// renders what is computed here, so the chart needs no script.
const (
	chartWidth     = 620
	chartBarX      = 98
	chartBarMax    = 360
	chartAmountX   = 472
	chartRowHeight = 20
	chartRowTop    = 16
	chartBarHeight = 12
	// chartTextOffset is how far above the label baseline the bar starts.
	chartTextOffset = 10
	// activityDays is the window of the daily chart.
	activityDays = 30
)

// Limits of the category section.
const (
	// maxCategories is how many categories the ranking lists.
	maxCategories = 8
	// categoryBarMax is the full bar length, a 100% category.
	categoryBarMax = 240
)

// currencyPEN is the currency of the dashboard sections: the sums of mixed
// currencies cannot be a chart or a percentage, so the chart, the category
// ranking and the month comparison use soles and report the rest separately.
const currencyPEN = "PEN"

// dayBar is one row of the activity chart: the day, its net expense and the
// ready-to-render geometry.
type dayBar struct {
	// Label is the day, "2006-01-02".
	Label string
	// Amount is the net PEN expense of the day, empty when there was none.
	Amount string
	// TextY is the baseline of the label and the amount.
	TextY int
	// BarY is the top of the bar.
	BarY int
	// Width is the bar length: the day's share of the tallest day of the
	// window, so the chart is proportional and deterministic.
	Width int
}

// categoryRow is one entry of the category ranking.
type categoryRow struct {
	// Name is the normalized category.
	Name string
	// Amount is the net PEN expense of the category.
	Amount string
	// Percent is the share of the net PEN expense, e.g. "42.0%".
	Percent string
	// Width is the small bar length, proportional to Percent.
	Width int
}

// monthCell is one month of the comparison table.
type monthCell struct {
	// Label is the month, "2006-01".
	Label string
	// Total is the net PEN expense of the month.
	Total string
}

// monthComparison is the current-vs-previous month table.
type monthComparison struct {
	Current  monthCell
	Previous monthCell
	// Delta is the signed percentage change, or "n/a" without a previous
	// month to compare with.
	Delta string
}

// buildDashboard fills the v2 sections of the page.
//
// Every section counts net expense only: internal transfers and duplicates are
// money that stayed in the user's own accounts, so they are in no bar, no
// percentage and no month total. The chart covers the last activityDays days
// and the category ranking covers the whole CSV. tz is the location the days
// and months are grouped and labelled in.
func buildDashboard(data *pageData, txs []agent.Transaction, now time.Time, tz *time.Location) {
	data.ChartWidth = chartWidth
	data.ChartHeight = chartRowTop + activityDays*chartRowHeight + 8
	data.BarX = chartBarX
	data.BarHeight = chartBarHeight
	data.AmountX = chartAmountX

	now = now.In(tz)
	windowStart := startOfDay(now, tz).AddDate(0, 0, -(activityDays - 1))
	windowEnd := startOfDay(now, tz)

	dayTotals := make(map[string]int64, activityDays)
	categoryTotals := make(map[string]int64)
	monthTotals := make(map[string]int64)
	var windowUSD int64

	for _, tx := range txs {
		if directionClass(tx.Direction) != agent.DirectionExpense || tx.InternalTransfer || tx.DuplicateOf != "" {
			continue
		}
		day := startOfDay(tx.EmailDate, tz)
		inWindow := !day.Before(windowStart) && !day.After(windowEnd)
		switch currencyOf(tx.Currency) {
		case currencyPEN:
			categoryTotals[categoryOf(tx.Category)] += tx.AmountCents
			monthTotals[tx.EmailDate.In(tz).Format("2006-01")] += tx.AmountCents
			if inWindow {
				dayTotals[day.Format("2006-01-02")] += tx.AmountCents
			}
		case "USD":
			if inWindow {
				windowUSD += tx.AmountCents
			}
		}
	}

	data.Days = buildDays(dayTotals, windowStart)
	if windowUSD > 0 {
		data.USDNote = "USD net expense in this window, not charted: " +
			agent.HumanizeAmount(windowUSD, "USD")
	}
	data.Categories = buildCategories(categoryTotals)
	data.Months = buildMonths(monthTotals, now)
}

// buildDays renders the activity rows, oldest first, with a row per day so the
// days without a movement stay visible as gaps.
func buildDays(dayTotals map[string]int64, windowStart time.Time) []dayBar {
	var maxDay int64
	for _, total := range dayTotals {
		if total > maxDay {
			maxDay = total
		}
	}

	days := make([]dayBar, 0, activityDays)
	for i := 0; i < activityDays; i++ {
		day := windowStart.AddDate(0, 0, i)
		label := day.Format("2006-01-02")
		total := dayTotals[label]
		bar := dayBar{
			Label: label,
			TextY: chartRowTop + i*chartRowHeight,
		}
		bar.BarY = bar.TextY - chartTextOffset
		if total > 0 {
			bar.Amount = agent.HumanizeAmount(total, currencyPEN)
			if maxDay > 0 {
				bar.Width = int(total * chartBarMax / maxDay)
			}
		}
		days = append(days, bar)
	}
	return days
}

// buildCategories ranks the net-expense categories, biggest first, keeping the
// top maxCategories. Equal amounts are ordered by name so the ranking never
// depends on map iteration order.
func buildCategories(categoryTotals map[string]int64) []categoryRow {
	type total struct {
		name  string
		cents int64
	}
	totals := make([]total, 0, len(categoryTotals))
	var netTotal int64
	for name, cents := range categoryTotals {
		totals = append(totals, total{name: name, cents: cents})
		netTotal += cents
	}
	sort.Slice(totals, func(i, j int) bool {
		if totals[i].cents != totals[j].cents {
			return totals[i].cents > totals[j].cents
		}
		return totals[i].name < totals[j].name
	})
	if len(totals) > maxCategories {
		totals = totals[:maxCategories]
	}

	rows := make([]categoryRow, 0, len(totals))
	for _, entry := range totals {
		row := categoryRow{
			Name:   entry.name,
			Amount: agent.HumanizeAmount(entry.cents, currencyPEN),
		}
		if netTotal > 0 {
			row.Percent = fmt.Sprintf("%.1f%%", float64(entry.cents)*100/float64(netTotal))
			row.Width = int(entry.cents * categoryBarMax / netTotal)
		}
		rows = append(rows, row)
	}
	return rows
}

// buildMonths compares the current month with the previous one.
func buildMonths(monthTotals map[string]int64, now time.Time) monthComparison {
	current := now.Format("2006-01")
	previous := now.AddDate(0, -1, 0).Format("2006-01")
	return monthComparison{
		Current: monthCell{
			Label: current,
			Total: agent.HumanizeAmount(monthTotals[current], currencyPEN),
		},
		Previous: monthCell{
			Label: previous,
			Total: agent.HumanizeAmount(monthTotals[previous], currencyPEN),
		},
		Delta: monthDelta(monthTotals[current], monthTotals[previous]),
	}
}

// monthDelta renders the change of a month against the previous one as a signed
// percentage. A month without previous expense has no percentage to compute, so
// it reports n/a instead of a division by zero.
func monthDelta(current, previous int64) string {
	if previous == 0 {
		return "n/a"
	}
	return fmt.Sprintf("%+.1f%%", float64(current-previous)*100/float64(previous))
}

// startOfDay truncates t to midnight in loc, the bucket of the daily chart.
func startOfDay(t time.Time, loc *time.Location) time.Time {
	t = t.In(loc)
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
}

// categoryOf normalizes a stored category for grouping and display.
func categoryOf(category string) string {
	category = strings.ToLower(strings.TrimSpace(category))
	if category == "" {
		return "other"
	}
	return category
}
