package binance

import (
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/c9s/bbgo/pkg/fixedpoint"
)

// Binance event keys are short and differ only by case ("V" and "v", "D" and "d", "pL" and "pl").
// encoding/json falls back to a case-insensitive match for a key without an exact field,
// so a new lowercase key overwrites (or fails to decode into) the uppercase field.
// Every short tag must therefore be marked case:strict.
func TestParseGo_ShortJsonTagsAreCaseStrict(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "parse.go", nil, 0)
	require.NoError(t, err)

	shortName := regexp.MustCompile(`^[A-Za-z]{1,2}$`)
	checked := 0
	ast.Inspect(file, func(n ast.Node) bool {
		field, ok := n.(*ast.Field)
		if !ok || field.Tag == nil {
			return true
		}

		tag, err := strconv.Unquote(field.Tag.Value)
		require.NoError(t, err)

		jsonTag, ok := reflect.StructTag(tag).Lookup("json")
		if !ok {
			return true
		}

		parts := strings.Split(jsonTag, ",")
		if !shortName.MatchString(parts[0]) {
			return true
		}

		checked++
		assert.Contains(t, parts[1:], "case:strict", "json tag %q (%s) must be case:strict", jsonTag, field.Names)
		return true
	})

	assert.NotZero(t, checked)
}

func TestParseExecutionReportEvent_CaseSensitiveKeys(t *testing.T) {
	// a margin listen key v2 execution report: "V" (self-trade prevention mode, string)
	// and "v" (prevented match id, number) are both present, as are "D" and "d".
	msg := `{"e":"executionReport","E":1796718793149,"s":"BTCUSDT","c":"web_dcfa76af67a34b3d8d2fb1d95d289832","S":"BUY","o":"LIMIT","f":"GTC","q":"0.00600000","p":"30000.00000000","P":"0.00000000","F":"0.00000000","g":-1,"C":"","x":"NEW","X":"NEW","r":"NONE","i":69931746682,"l":"0.00000000","z":"0.00000000","L":"0.00000000","n":"0","N":null,"T":1796718793148,"t":-1,"I":148208531228,"w":true,"m":false,"O":1796718793148,"Z":"0.00000000","Y":"0.00000000","Q":"0.00000000","j":0,"d":0,"D":0,"J":0,"V":"EXPIRE_MAKER","u":0,"v":0,"U":0,"A":"0.00000000","B":"0.00000000","Cs":"","pl":"0.00000000","pL":"0.00000000","pY":"0.00000000","eR":"","is":true}`

	e, err := parseWebSocketEvent([]byte(msg))
	require.NoError(t, err)

	report, ok := e.(*ExecutionReportEvent)
	require.True(t, ok)
	assert.Equal(t, "BTCUSDT", report.Symbol)
	assert.Equal(t, "BUY", report.Side)
	assert.Equal(t, "web_dcfa76af67a34b3d8d2fb1d95d289832", report.ClientOrderID)
	assert.Equal(t, "", report.OriginalClientOrderID)
	assert.Equal(t, "NEW", report.CurrentExecutionType)
	assert.Equal(t, int64(69931746682), report.OrderID)
	assert.Equal(t, fixedpoint.MustNewFromString("0.006"), report.OrderQuantity)
	assert.Equal(t, fixedpoint.MustNewFromString("30000"), report.OrderPrice)
	require.NotNil(t, report.SelfTradePreventionMode)
	assert.Equal(t, "EXPIRE_MAKER", *report.SelfTradePreventionMode)

	order, err := report.Order(true, false)
	require.NoError(t, err)
	assert.Equal(t, uint64(69931746682), order.OrderID)
}

func TestParseExecutionReportEvent_LowercaseKeyDoesNotOverwrite(t *testing.T) {
	// "d" (trailing delta) must not be written into TrailingTime ("D")
	e, err := parseWebSocketEvent([]byte(`{"e":"executionReport","s":"BTCUSDT","D":1796718793148,"d":5}`))
	require.NoError(t, err)

	report := e.(*ExecutionReportEvent)
	assert.Equal(t, int64(1796718793148), report.TrailingTime.Time().UnixMilli())
}
