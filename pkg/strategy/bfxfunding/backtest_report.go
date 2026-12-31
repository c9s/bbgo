package bfxfunding

import (
	_ "embed"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

//go:embed backtest_report.html
var backtestReportHTML string

// backtestReport is the data of the report. The APRs are simple annual rates on the whole capital, in ratio:
// the interest is not reinvested, like the live strategy with a fixed amount.
type backtestReport struct {
	Currency  string    `json:"currency"`
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	Days      float64   `json:"days"`
	Trades    int       `json:"trades"`
	Capital   float64   `json:"capital"`
	FeeRate   float64   `json:"feeRate"`
	FillShare float64   `json:"fillShare"`

	// MarketAPR is what lending the whole capital all the time at the average rate of the market would earn after the fee
	MarketAPR float64 `json:"marketAPR"`

	Parameters []reportParameter `json:"parameters"`
	Scenarios  []scenarioReport  `json:"scenarios"`

	sims []*simulation
}

type reportParameter struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type scenarioReport struct {
	ChannelWindow string `json:"channelWindow"`
	HoldDays      int    `json:"holdDays"`

	NetAPR      float64 `json:"netAPR"`
	GrossAPR    float64 `json:"grossAPR"`
	NetInterest float64 `json:"netInterest"`
	Fee         float64 `json:"fee"`

	// Utilization is the average share of the capital that was lent
	Utilization float64 `json:"utilization"`

	// LentAPR is the average rate of the lent capital before the fee
	LentAPR float64 `json:"lentAPR"`

	Loans       int     `json:"loans"`
	Offers      int     `json:"offers"`
	Canceled    int     `json:"canceled"`
	AvgLoanDays float64 `json:"avgLoanDays"`

	// AvgFillHours is the average time from placing an offer to its fill, weighted by the amount
	AvgFillHours float64 `json:"avgFillHours"`

	Tiers  []tierReport   `json:"tiers"`
	Months []periodReport `json:"months"`
	Daily  []periodReport `json:"daily"`
}

type tierReport struct {
	Tier Tier `json:"tier"`

	// CapitalShare is the average share of the capital lent by the tier
	CapitalShare  float64 `json:"capitalShare"`
	InterestShare float64 `json:"interestShare"`
	LentAPR       float64 `json:"lentAPR"`
	Loans         int     `json:"loans"`
	AvgLoanDays   float64 `json:"avgLoanDays"`
}

// periodReport is the result of a day or a month
type periodReport struct {
	Date        string  `json:"date"`
	Days        float64 `json:"days"`
	NetInterest float64 `json:"netInterest"`
	NetAPR      float64 `json:"netAPR"`
	MarketAPR   float64 `json:"marketAPR"`
	Utilization float64 `json:"utilization"`
	LentAPR     float64 `json:"lentAPR"`
	ChannelAPR  float64 `json:"channelAPR,omitempty"`
	HighRateAPR float64 `json:"highRateAPR,omitempty"`
}

func ratio(a, b float64) float64 {
	if b == 0 {
		return 0
	}

	return a / b
}

// averageRates returns the volume-weighted average rate of every UTC day in [start, end)
func (h *tradeHistory) averageRates(start, end time.Time) map[string]float64 {
	type sum struct{ volume, interest float64 }
	sums := make(map[int64]*sum)
	for i := h.firstAfter(start); i < len(h.trades) && h.trades[i].time < end.UnixMilli(); i++ {
		t := &h.trades[i]
		d := t.time / day.Milliseconds()
		if sums[d] == nil {
			sums[d] = &sum{}
		}

		sums[d].volume += float64(t.volume)
		sums[d].interest += float64(t.volume) * h.rates[t.rate]
	}

	rates := make(map[string]float64, len(sums))
	for d, s := range sums {
		rates[formatDate(time.UnixMilli(d*day.Milliseconds()))] = ratio(s.interest, s.volume)
	}

	return rates
}

func (s *Strategy) newBacktestReport(h *tradeHistory, start, end time.Time, sims []*simulation) *backtestReport {
	r := &backtestReport{
		Currency:  s.Currency,
		Start:     start,
		End:       end,
		Days:      end.Sub(start).Hours() / 24,
		Trades:    len(h.trades) - h.firstAfter(start),
		Capital:   s.Amount.Float64(),
		FeeRate:   s.Backtest.FeeRate,
		FillShare: s.Backtest.FillShare,
		sims:      sims,
	}

	add := func(name, format string, args ...any) {
		r.Parameters = append(r.Parameters, reportParameter{Name: name, Value: fmt.Sprintf(format, args...)})
	}
	add("amount", "%s", s.Amount)
	add("minRate", "%s", formatRate(s.MinRate.Float64()))
	add("lookback", "%s", formatDays(s.Lookback.Duration()))
	add("recomputeInterval", "%s", s.RecomputeInterval.Duration())
	add("minOfferAmount / maxOfferAmount", "%s / %s", s.MinOfferAmount, s.MaxOfferAmount)
	add("highRate.percentile / ceilPercentile", "%g / %g", s.HighRate.Percentile, s.HighRate.CeilPercentile)
	add("highRate.maxRatio / volumeShare", "%g / %g", s.HighRate.MaxRatio, s.HighRate.VolumeShare)
	add("highRate.levels / rezoneTolerance", "%d / %g", s.HighRate.Levels, s.HighRate.RezoneTolerance)
	add("channel percentiles", "%g ~ %g", s.Channel.LowerPercentile, s.Channel.UpperPercentile)
	add("channel.repriceTolerance / periodRateTolerance", "%g / %g", s.Channel.RepriceTolerance, s.Channel.PeriodRateTolerance)
	add("backtest.feeRate / fillShare", "%g / %g", r.FeeRate, r.FillShare)

	marketRates := h.averageRates(start, end)
	for _, sim := range sims {
		sc := r.newScenario(sim, marketRates)
		r.Scenarios = append(r.Scenarios, sc)
	}

	var marketDays float64
	for _, d := range r.Scenarios[0].Daily {
		r.MarketAPR += d.MarketAPR * d.Days
		marketDays += d.Days
	}

	r.MarketAPR = ratio(r.MarketAPR, marketDays)
	return r
}

func (r *backtestReport) newScenario(sim *simulation, marketRates map[string]float64) scenarioReport {
	sc := scenarioReport{
		ChannelWindow: formatDays(sim.ChannelWindow),
		HoldDays:      sim.HoldDays,
		Loans:         len(sim.Loans),
		Offers:        sim.Offers,
		Canceled:      sim.Canceled,
	}

	net := 1 - r.FeeRate
	period := func(date string, days, lentDays, interest, marketInterest float64) periodReport {
		return periodReport{
			Date: date, Days: days,
			NetInterest: interest * net,
			NetAPR:      ratio(interest*net, r.Capital*days) * 365,
			MarketAPR:   ratio(marketInterest, days) * net * 365,
			Utilization: ratio(lentDays, r.Capital*days),
			LentAPR:     ratio(interest, lentDays) * 365,
		}
	}

	type sums struct{ days, lentDays, interest, market float64 }
	var total, month sums
	tierLent, tierInterest := map[Tier]float64{}, map[Tier]float64{}
	for i, d := range sim.Days {
		date := formatDate(d.Date)
		var s sums
		s.days, s.market = d.Days, marketRates[date]*d.Days
		for _, tier := range []Tier{TierHighRate, TierChannel} {
			s.lentDays += d.LentDays[tier]
			s.interest += d.Interest[tier]
			tierLent[tier] += d.LentDays[tier]
			tierInterest[tier] += d.Interest[tier]
		}

		p := period(date, s.days, s.lentDays, s.interest, s.market)
		p.ChannelAPR, p.HighRateAPR = d.ChannelUpper*365, d.ZoneFloor*365
		sc.Daily = append(sc.Daily, p)

		for _, acc := range []*sums{&total, &month} {
			acc.days += s.days
			acc.lentDays += s.lentDays
			acc.interest += s.interest
			acc.market += s.market
		}

		if i == len(sim.Days)-1 || sim.Days[i+1].Date.Month() != d.Date.Month() {
			sc.Months = append(sc.Months, period(date[:7], month.days, month.lentDays, month.interest, month.market))
			month = sums{}
		}
	}

	all := period("", total.days, total.lentDays, total.interest, total.market)
	sc.NetAPR, sc.NetInterest = all.NetAPR, all.NetInterest
	sc.Utilization, sc.LentAPR = all.Utilization, all.LentAPR
	sc.GrossAPR = sc.NetAPR / net
	sc.Fee = total.interest * r.FeeRate

	var amount, loanDays, fillHours float64
	tierAmount, tierLoanDays, tierLoans := map[Tier]float64{}, map[Tier]float64{}, map[Tier]int{}
	for _, l := range sim.Loans {
		days := l.Amount * l.End.Sub(l.Start).Hours() / 24
		amount += l.Amount
		loanDays += days
		fillHours += l.Amount * l.Start.Sub(l.PlacedAt).Hours()
		tierAmount[l.Tier] += l.Amount
		tierLoanDays[l.Tier] += days
		tierLoans[l.Tier]++
	}

	sc.AvgLoanDays = ratio(loanDays, amount)
	sc.AvgFillHours = ratio(fillHours, amount)
	for _, tier := range []Tier{TierHighRate, TierChannel} {
		sc.Tiers = append(sc.Tiers, tierReport{
			Tier:          tier,
			CapitalShare:  ratio(tierLent[tier], r.Capital*total.days),
			InterestShare: ratio(tierInterest[tier], total.interest),
			LentAPR:       ratio(tierInterest[tier], tierLent[tier]) * 365,
			Loans:         tierLoans[tier],
			AvgLoanDays:   ratio(tierLoanDays[tier], tierAmount[tier]),
		})
	}

	return sc
}

func (r *backtestReport) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "backtest of %s, %s ~ %s (%.0f days), capital %g, %d trades\n",
		r.Currency, formatDate(r.Start), formatDate(r.End), r.Days, r.Capital, r.Trades)
	fmt.Fprintf(&b, "  the net APR of the average market rate, always lent: %.2f%%\n", r.MarketAPR*100)
	fmt.Fprintf(&b, "  %-8s %-12s %8s %8s %8s %8s %10s %8s", "window", "loans kept", "net APR", "lent", "avg rate", "loans", "loan days", "fill hrs")
	for _, sc := range r.Scenarios {
		fmt.Fprintf(&b, "\n  %-8s %-12s %7.2f%% %7.1f%% %7.2f%% %8d %10.1f %8.1f",
			sc.ChannelWindow, formatHoldDays(sc.HoldDays), sc.NetAPR*100, sc.Utilization*100, sc.LentAPR*100,
			sc.Loans, sc.AvgLoanDays, sc.AvgFillHours)
	}

	return b.String()
}

// write writes report.html, summary.json and the CSV files of the main scenario, and returns the path of the report
func (r *backtestReport) write(outputDir string) (string, error) {
	dir := filepath.Join(outputDir, fmt.Sprintf("%s_%s_%s", r.Currency, formatDate(r.Start), formatDate(r.End)))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return "", err
	}

	if err := os.WriteFile(filepath.Join(dir, "summary.json"), data, 0o600); err != nil {
		return "", err
	}

	if err := writeCSV(filepath.Join(dir, "daily.csv"), r.dailyRows()); err != nil {
		return "", err
	}

	if err := writeCSV(filepath.Join(dir, "loans.csv"), r.loanRows()); err != nil {
		return "", err
	}

	tmpl, err := template.New("report").Parse(backtestReportHTML)
	if err != nil {
		return "", err
	}

	path := filepath.Join(dir, "report.html")
	f, err := os.Create(path)
	if err != nil {
		return "", err
	}

	if err := tmpl.Execute(f, r); err != nil {
		_ = f.Close()
		return "", err
	}

	return path, f.Close()
}

func (r *backtestReport) dailyRows() [][]string {
	rows := [][]string{{"date", "net_interest", "net_apr", "market_apr", "utilization", "lent_apr", "channel_apr", "high_rate_apr"}}
	for _, d := range r.Scenarios[0].Daily {
		rows = append(rows, []string{d.Date, formatFloat(d.NetInterest), formatFloat(d.NetAPR), formatFloat(d.MarketAPR),
			formatFloat(d.Utilization), formatFloat(d.LentAPR), formatFloat(d.ChannelAPR), formatFloat(d.HighRateAPR)})
	}

	return rows
}

func (r *backtestReport) loanRows() [][]string {
	rows := [][]string{{"tier", "amount", "daily_rate", "period", "placed_at", "start", "end"}}
	for _, l := range r.sims[0].Loans {
		rows = append(rows, []string{string(l.Tier), formatFloat(l.Amount), formatFloat(l.Rate), strconv.Itoa(l.Period),
			l.PlacedAt.Format(time.RFC3339), l.Start.Format(time.RFC3339), l.End.Format(time.RFC3339)})
	}

	return rows
}

func writeCSV(path string, rows [][]string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}

	if err := csv.NewWriter(f).WriteAll(rows); err != nil {
		_ = f.Close()
		return err
	}

	return f.Close()
}

func formatFloat(f float64) string {
	return strconv.FormatFloat(f, 'f', 8, 64)
}

func formatDays(d time.Duration) string {
	if d%day == 0 {
		return fmt.Sprintf("%dd", d/day)
	}

	return fmt.Sprintf("%gh", d.Hours())
}

func formatHoldDays(days int) string {
	if days == 0 {
		return "full period"
	}

	return fmt.Sprintf("max %dd", days)
}
