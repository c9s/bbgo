package types

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"sort"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

type PriceVolume struct {
	Price, Volume fixedpoint.Value
}

func NewPriceVolume(p, v fixedpoint.Value) PriceVolume {
	return PriceVolume{
		Price:  p,
		Volume: v,
	}
}

func (p PriceVolume) InQuote() fixedpoint.Value {
	return p.Price.Mul(p.Volume)
}

func (p PriceVolume) Equals(b PriceVolume) bool {
	return p.Price.Eq(b.Price) && p.Volume.Eq(b.Volume)
}

func (p PriceVolume) String() string {
	return fmt.Sprintf("PriceVolume{ Price: %s, Volume: %s }", p.Price.String(), p.Volume.String())
}

func (p PriceVolume) IsZero() bool {
	return p.Price.IsZero() && p.Volume.IsZero()
}

type PriceVolumeSlice []PriceVolume

func (slice PriceVolumeSlice) Len() int           { return len(slice) }
func (slice PriceVolumeSlice) Less(i, j int) bool { return slice[i].Price.Compare(slice[j].Price) < 0 }
func (slice PriceVolumeSlice) Swap(i, j int)      { slice[i], slice[j] = slice[j], slice[i] }

// Trim removes the pairs that volume = 0
func (slice PriceVolumeSlice) Trim() (pvs PriceVolumeSlice) {
	for _, pv := range slice {
		if pv.Volume.Sign() > 0 {
			pvs = append(pvs, pv)
		}
	}

	return pvs
}

func (slice PriceVolumeSlice) CopyDepth(depth int) PriceVolumeSlice {
	if depth == 0 || depth > len(slice) {
		return slice.Copy()
	}

	var s = make(PriceVolumeSlice, depth)
	copy(s, slice[:depth])
	return s
}

func (slice PriceVolumeSlice) Copy() PriceVolumeSlice {
	var s = make(PriceVolumeSlice, len(slice))
	copy(s, slice)
	return s
}

func (slice PriceVolumeSlice) Second() (PriceVolume, bool) {
	if len(slice) > 1 {
		return slice[1], true
	}
	return PriceVolume{}, false
}

func (slice PriceVolumeSlice) First() (PriceVolume, bool) {
	if len(slice) > 0 {
		return slice[0], true
	}
	return PriceVolume{}, false
}

// ElemOrLast returns the element on the index i, if i is out of range, it will return the last element
func (slice PriceVolumeSlice) ElemOrLast(i int) (PriceVolume, bool) {
	if len(slice) == 0 {
		return PriceVolume{}, false
	}

	if i > len(slice)-1 {
		return slice[len(slice)-1], true
	}

	return slice[i], true
}

// IndexByQuoteVolumeDepth returns the index of the price volume slice by the required quote volume depth
func (slice PriceVolumeSlice) IndexByQuoteVolumeDepth(requiredQuoteVolume fixedpoint.Value) int {
	var totalQuoteVolume = fixedpoint.Zero
	for x, pv := range slice {
		// this should use float64 multiply
		quoteVolume := fixedpoint.Mul(pv.Volume, pv.Price)
		totalQuoteVolume = totalQuoteVolume.Add(quoteVolume)
		if totalQuoteVolume.Compare(requiredQuoteVolume) >= 0 {
			return x
		}
	}

	// depth not enough
	return -1
}

func (slice PriceVolumeSlice) SumDepth() fixedpoint.Value {
	var total = fixedpoint.Zero
	for _, pv := range slice {
		total = total.Add(pv.Volume)
	}

	return total
}

func (slice PriceVolumeSlice) SumDepthInQuote() fixedpoint.Value {
	var total = fixedpoint.Zero

	for _, pv := range slice {
		quoteVolume := fixedpoint.Mul(pv.Price, pv.Volume)
		total = total.Add(quoteVolume)
	}

	return total
}

func (slice PriceVolumeSlice) IndexByVolumeDepth(requiredVolume fixedpoint.Value) int {
	var tv = fixedpoint.Zero
	for x, el := range slice {
		tv = tv.Add(el.Volume)
		if tv.Compare(requiredVolume) >= 0 {
			return x
		}
	}

	// depth not enough
	return -1
}

func (slice PriceVolumeSlice) InsertAt(idx int, pv PriceVolume) PriceVolumeSlice {
	rear := append([]PriceVolume{}, slice[idx:]...)
	newSlice := append(slice[:idx], pv)
	return append(newSlice, rear...)
}

func (slice PriceVolumeSlice) Remove(price fixedpoint.Value, descending bool) PriceVolumeSlice {
	matched, idx := slice.Find(price, descending)
	if matched.Price.Compare(price) != 0 || matched.Price.IsZero() {
		return slice
	}

	return append(slice[:idx], slice[idx+1:]...)
}

// Find finds the pair by the given price, this function is a read-only
// operation, so we use the value receiver to avoid copy value from the pointer
// If the price is not found, it will return the index where the price can be inserted at.
// true for descending (bid orders), false for ascending (ask orders)
func (slice PriceVolumeSlice) Find(price fixedpoint.Value, descending bool) (pv PriceVolume, idx int) {
	idx = sort.Search(len(slice), func(i int) bool {
		if descending {
			return slice[i].Price.Compare(price) <= 0
		}
		return slice[i].Price.Compare(price) >= 0
	})

	if idx >= len(slice) || slice[idx].Price.Compare(price) != 0 {
		return pv, idx
	}

	pv = slice[idx]

	return pv, idx
}

func (slice PriceVolumeSlice) Upsert(pv PriceVolume, descending bool) PriceVolumeSlice {
	if len(slice) == 0 {
		return append(slice, pv)
	}

	price := pv.Price
	_, idx := slice.Find(price, descending)
	if idx >= len(slice) || slice[idx].Price.Compare(price) != 0 {
		return slice.InsertAt(idx, pv)
	}

	slice[idx].Volume = pv.Volume
	return slice
}

func (slice *PriceVolumeSlice) UnmarshalJSON(b []byte) error {
	s, err := ParsePriceVolumeSliceJSON(b)
	if err != nil {
		return err
	}

	*slice = s
	return nil
}

// ParsePriceVolumeKvSliceJSON parses a JSON array of objects into PriceVolumeSlice
// [{"Price":...,"Volume":...}, ...]
func ParsePriceVolumeKvSliceJSON(b []byte) (PriceVolumeSlice, error) {
	type S PriceVolumeSlice
	var ts S

	err := json.Unmarshal(b, &ts)
	if err != nil {
		return nil, err
	}

	if len(ts) > 0 && ts[0].Price.IsZero() {
		return nil, fmt.Errorf("unable to parse price volume slice correctly, input given: %s", string(b))
	}

	return PriceVolumeSlice(ts), nil
}

// ParsePriceVolumeSliceJSON tries to parse a 2 dimensional string array into a PriceVolumeSlice
//
//	[["9000", "10"], ["9900", "10"], ... ]
//
// if parse failed, then it will try to parse the JSON array of objects, function ParsePriceVolumeKvSliceJSON will be called.
//
// This is called for every depth message, so it reads the entries straight into the slice.
func ParsePriceVolumeSliceJSON(b []byte) (slice PriceVolumeSlice, err error) {
	// fallback unmarshalling: if the prefix looks like an object array
	if bytes.HasPrefix(b, []byte(`[{`)) {
		return ParsePriceVolumeKvSliceJSON(b)
	}

	if bytes.Equal(b, []byte("null")) {
		return nil, nil
	}

	dec := jsontext.NewDecoder(bytes.NewBuffer(b))
	if err := readJSONDelim(dec, '['); err != nil {
		return nil, err
	}

	for dec.PeekKind() != ']' {
		if err := readJSONDelim(dec, '['); err != nil {
			return nil, err
		}

		var entry [2]fixedpoint.Value
		n := 0
		for ; dec.PeekKind() != ']'; n++ {
			val, err := dec.ReadValue()
			if err != nil {
				return nil, err
			}

			// some exchanges send more than two elements
			var v fixedpoint.Value
			if err := v.UnmarshalJSON(val); err != nil {
				return nil, err
			}

			if n < len(entry) {
				entry[n] = v
			}
		}

		if err := readJSONDelim(dec, ']'); err != nil {
			return nil, err
		}

		if n < len(entry) {
			return nil, fmt.Errorf("incorrect price volume entry length %d, expected at least 2", n)
		}

		// kucoin returns price in 0, we should skip
		if entry[0].IsZero() {
			continue
		}

		slice = append(slice, PriceVolume{Price: entry[0], Volume: entry[1]})
	}

	if err := readJSONDelim(dec, ']'); err != nil {
		return nil, err
	}

	// nothing is allowed after the array
	if _, err := dec.ReadToken(); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after the price volume array: %s", b)
	}

	return slice, nil
}

func readJSONDelim(dec *jsontext.Decoder, delim jsontext.Kind) error {
	token, err := dec.ReadToken()
	if err != nil {
		return err
	}

	if token.Kind() != delim {
		return fmt.Errorf("unexpected json %s, expecting %s", token.Kind(), delim)
	}

	return nil
}

// AverageDepthPriceByQuote calculates the average price by the required quote depth
// maxLevel is the maximum level to calculate the average price
func (slice PriceVolumeSlice) AverageDepthPriceByQuote(requiredDepthInQuote fixedpoint.Value, maxLevel int) fixedpoint.Value {
	if len(slice) == 0 {
		return fixedpoint.Zero
	}

	remainingQuote := requiredDepthInQuote
	totalQuoteAmount := fixedpoint.Zero
	totalQuantity := fixedpoint.Zero

	l := len(slice)
	if maxLevel > 0 {
		l = min(l, maxLevel)
	}

	for i := 0; i < l; i++ {
		pv := slice[i]

		quoteVolume := pv.Price.Mul(pv.Volume)

		if remainingQuote.Compare(quoteVolume) >= 0 {
			totalQuantity = totalQuantity.Add(pv.Volume)
			totalQuoteAmount = totalQuoteAmount.Add(quoteVolume)
			remainingQuote = remainingQuote.Sub(quoteVolume)
		} else {
			baseAmount := remainingQuote.Div(pv.Price)
			totalQuantity = totalQuantity.Add(baseAmount)
			totalQuoteAmount = totalQuoteAmount.Add(remainingQuote)
			remainingQuote = fixedpoint.Zero
			break
		}
	}

	if totalQuantity.IsZero() {
		return fixedpoint.Zero
	}

	return totalQuoteAmount.Div(totalQuantity)
}

func (slice PriceVolumeSlice) InPriceRange(midPrice fixedpoint.Value, side SideType, r fixedpoint.Value) (sub PriceVolumeSlice) {
	switch side {
	case SideTypeSell:
		boundaryPrice := midPrice.Add(midPrice.Mul(r))
		for _, pv := range slice {
			if pv.Price.Compare(boundaryPrice) <= 0 {
				sub = append(sub, pv)
			}
		}

	case SideTypeBuy:
		boundaryPrice := midPrice.Sub(midPrice.Mul(r))
		for _, pv := range slice {
			if pv.Price.Compare(boundaryPrice) >= 0 {
				sub = append(sub, pv)
			}
		}
	}

	return sub
}

// AverageDepthPrice uses the required total quantity to calculate the corresponding price
func (slice PriceVolumeSlice) AverageDepthPrice(requiredQuantity fixedpoint.Value) fixedpoint.Value {
	// rest quantity
	rq := requiredQuantity
	totalAmount := fixedpoint.Zero

	if len(slice) == 0 {
		return fixedpoint.Zero
	} else if slice[0].Volume.Compare(requiredQuantity) >= 0 {
		return slice[0].Price
	}

	for i := 0; i < len(slice); i++ {
		pv := slice[i]
		if pv.Volume.Compare(rq) >= 0 {
			totalAmount = totalAmount.Add(rq.Mul(pv.Price))
			rq = fixedpoint.Zero
			break
		}

		totalAmount = totalAmount.Add(pv.Volume.Mul(pv.Price))
		rq = rq.Sub(pv.Volume)
	}

	return totalAmount.Div(requiredQuantity.Sub(rq))
}
