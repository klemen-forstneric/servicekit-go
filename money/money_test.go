package money_test

import (
	"testing"

	"github.com/shopspring/decimal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/klemen-forstneric/servicekit-go/errorsx"
	"github.com/klemen-forstneric/servicekit-go/money"
)

func TestNew_NormalizesCurrencyAndAllowsNegative(t *testing.T) {
	m, err := money.New(decimal.NewFromInt(-5), " usd ")
	require.NoError(t, err)
	assert.Equal(t, "USD", m.Currency)
	assert.True(t, m.IsNegative())
}

func TestNew_AcceptsTokensOfLength3To5(t *testing.T) {
	for _, cur := range []string{"USD", "SXT", "usdc", "WBTC0"} {
		m, err := money.New(decimal.NewFromInt(1), cur)
		require.NoError(t, err, cur)
		assert.Len(t, m.Currency, len(cur))
	}
}

func TestNew_RejectsInvalidCurrency(t *testing.T) {
	for _, cur := range []string{"US", "TOOLONG", "dollars", "U$D", ""} {
		_, err := money.New(decimal.NewFromInt(1), cur)
		require.ErrorIs(t, err, money.ErrInvalidCurrency, cur)
	}
}

func TestAdd_KeepsCurrencyAndSums(t *testing.T) {
	a, _ := money.New(decimal.NewFromInt(10), "USD")
	b, _ := money.New(decimal.NewFromInt(-3), "USD")
	sum := a.Add(b)
	assert.Equal(t, "USD", sum.Currency)
	assert.True(t, sum.Amount.Equal(decimal.NewFromInt(7)))
	assert.False(t, sum.IsNegative())
}

func TestAdd_DoesNotCheckThatCurrenciesMatch(t *testing.T) {
	usd, _ := money.New(decimal.NewFromInt(10), "USD")
	eur, _ := money.New(decimal.NewFromInt(3), "EUR")

	sum := usd.Add(eur)

	assert.Equal(t, "USD", sum.Currency)
	assert.True(t, sum.Amount.Equal(decimal.NewFromInt(13)))
}

func TestSameCurrency(t *testing.T) {
	a, _ := money.New(decimal.NewFromInt(1), "USD")
	b, _ := money.New(decimal.NewFromInt(1), "EUR")
	assert.False(t, a.SameCurrency(b))
	assert.True(t, a.SameCurrency(a))
}

func TestZero_KeepsCurrencyAndClearsAmount(t *testing.T) {
	m, err := money.New(decimal.NewFromInt(10), "USD")
	require.NoError(t, err)

	z := m.Zero()

	assert.True(t, z.IsZero())
	assert.Equal(t, "USD", z.Currency)
	assert.True(t, m.Amount.Equal(decimal.NewFromInt(10)))
}

func TestNew_InvalidCurrencyIsCoded(t *testing.T) {
	_, err := money.New(decimal.Zero, "X")
	assert.Equal(t, "invalid_currency", errorsx.Code(err))
	assert.ErrorIs(t, err, money.ErrInvalidCurrency)
}

func TestIsPositive(t *testing.T) {
	pos, _ := money.New(decimal.NewFromInt(5), "TOK")
	zero, _ := money.New(decimal.Zero, "TOK")
	neg, _ := money.New(decimal.NewFromInt(-5), "TOK")

	assert.True(t, pos.IsPositive())
	assert.False(t, zero.IsPositive())
	assert.False(t, neg.IsPositive())
}

func TestEqual(t *testing.T) {
	a, _ := money.New(decimal.RequireFromString("10"), "USD")
	b, _ := money.New(decimal.RequireFromString("10.00"), "USD")
	c, _ := money.New(decimal.RequireFromString("10"), "EUR")
	d, _ := money.New(decimal.RequireFromString("11"), "USD")
	zeroUSD, _ := money.New(decimal.Zero, "USD")
	zeroEUR, _ := money.New(decimal.Zero, "EUR")

	assert.True(t, a.Equal(b))
	assert.False(t, a.Equal(c))
	assert.False(t, a.Equal(d))
	assert.False(t, zeroUSD.Equal(zeroEUR))
}

func TestNeg(t *testing.T) {
	pos, _ := money.New(decimal.RequireFromString("12.5"), "TOK")
	neg := pos.Neg()
	assert.Equal(t, "TOK", neg.Currency)
	assert.True(t, neg.Amount.Equal(decimal.RequireFromString("-12.5")))
	assert.True(t, pos.Amount.Equal(decimal.RequireFromString("12.5")))

	back := neg.Neg()
	assert.True(t, back.Equal(pos))

	zero, _ := money.New(decimal.Zero, "TOK")
	assert.True(t, zero.Neg().Equal(zero))
}

func TestAbs(t *testing.T) {
	neg, _ := money.New(decimal.RequireFromString("-12.5"), "TOK")
	pos, _ := money.New(decimal.RequireFromString("12.5"), "TOK")

	got := neg.Abs()
	assert.True(t, got.Equal(pos))
	assert.True(t, neg.Amount.Equal(decimal.RequireFromString("-12.5")))

	assert.True(t, pos.Abs().Equal(pos))

	zero, _ := money.New(decimal.Zero, "TOK")
	assert.True(t, zero.Abs().Equal(zero))
}
