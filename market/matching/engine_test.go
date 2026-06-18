package matching

import (
	"fmt"
	"math/rand"
	"testing"

	"github.com/shopspring/decimal"
	"github.com/tent-of-trials/market/orderbook"
	"github.com/tent-of-trials/market/types"
)

const testSymbol = types.Symbol("TEST-USD")

func TestPriceTimePriorityForAskBook(t *testing.T) {
	engine, _ := newTestEngine()
	askHigh := testLimitOrder("ask-high", types.Sell, "101", "1")
	askOld := testLimitOrder("ask-old", types.Sell, "100", "1")
	askNew := testLimitOrder("ask-new", types.Sell, "100", "1")
	askLow := testLimitOrder("ask-low", types.Sell, "99", "1")

	placeOrders(t, engine, askHigh, askOld, askNew, askLow)
	trades, err := engine.PlaceOrder(testLimitOrder("buy-taker", types.Buy, "101", "4"))
	if err != nil {
		t.Fatalf("place crossing buy: %v", err)
	}

	assertTradeSellOrderIDs(t, trades, []string{"ask-low", "ask-old", "ask-new", "ask-high"})
}

func TestPriceTimePriorityForBidBook(t *testing.T) {
	engine, _ := newTestEngine()
	bidLow := testLimitOrder("bid-low", types.Buy, "99", "1")
	bidOld := testLimitOrder("bid-old", types.Buy, "100", "1")
	bidNew := testLimitOrder("bid-new", types.Buy, "100", "1")
	bidHigh := testLimitOrder("bid-high", types.Buy, "101", "1")

	placeOrders(t, engine, bidLow, bidOld, bidNew, bidHigh)
	trades, err := engine.PlaceOrder(testLimitOrder("sell-taker", types.Sell, "99", "4"))
	if err != nil {
		t.Fatalf("place crossing sell: %v", err)
	}

	assertTradeBuyOrderIDs(t, trades, []string{"bid-high", "bid-old", "bid-new", "bid-low"})
}

func TestPartialFillsLeaveCorrectRemainingQuantity(t *testing.T) {
	engine, book := newTestEngine()
	restingAsk := testLimitOrder("ask-10", types.Sell, "100", "10")
	placeOrders(t, engine, restingAsk)

	trades, err := engine.PlaceOrder(testLimitOrder("buy-4", types.Buy, "100", "4"))
	if err != nil {
		t.Fatalf("place partial buy: %v", err)
	}
	if len(trades) != 1 {
		t.Fatalf("expected one partial-fill trade, got %d", len(trades))
	}
	assertDecimalEqual(t, "trade quantity", trades[0].Quantity, dec("4"))
	assertDecimalEqual(t, "resting ask remaining", restingAsk.RemainingQty, dec("6"))
	if restingAsk.Status != types.PartiallyFilled {
		t.Fatalf("expected resting ask to be partially filled, got status %v", restingAsk.Status)
	}

	asks := book.GetAsks()
	if len(asks) != 1 {
		t.Fatalf("expected one ask level after partial fill, got %d", len(asks))
	}
	assertDecimalEqual(t, "ask level quantity", asks[0].Quantity, dec("6"))
	if asks[0].Count != 1 {
		t.Fatalf("expected ask level count 1 after partial fill, got %d", asks[0].Count)
	}
}

func TestCanceledAndFilledOrdersCannotMatchAgain(t *testing.T) {
	engine, _ := newTestEngine()
	cancelledAsk := testLimitOrder("cancelled-ask", types.Sell, "100", "1")
	placeOrders(t, engine, cancelledAsk)
	if err := engine.CancelOrder(testSymbol, cancelledAsk.ID); err != nil {
		t.Fatalf("cancel resting ask: %v", err)
	}

	trades, err := engine.PlaceOrder(testLimitOrder("buy-after-cancel", types.Buy, "101", "1"))
	if err != nil {
		t.Fatalf("place buy after cancel: %v", err)
	}
	if len(trades) != 0 {
		t.Fatalf("cancelled order matched again; got %d trades", len(trades))
	}
	if cancelledAsk.Status != types.Cancelled {
		t.Fatalf("cancelled ask status changed to %v", cancelledAsk.Status)
	}
	assertDecimalEqual(t, "cancelled ask filled quantity", cancelledAsk.FilledQty, decimal.Zero)

	engine, _ = newTestEngine()
	filledBid := testLimitOrder("filled-bid", types.Buy, "101", "1")
	placeOrders(t, engine, filledBid)
	trades, err = engine.PlaceOrder(testLimitOrder("first-seller", types.Sell, "100", "1"))
	if err != nil {
		t.Fatalf("place first seller: %v", err)
	}
	if len(trades) != 1 || trades[0].BuyOrderID != filledBid.ID {
		t.Fatalf("expected filled-bid to match once, got trades %#v", trades)
	}
	if filledBid.Status != types.Filled {
		t.Fatalf("expected filled bid status Filled, got %v", filledBid.Status)
	}

	trades, err = engine.PlaceOrder(testLimitOrder("second-seller", types.Sell, "100", "1"))
	if err != nil {
		t.Fatalf("place second seller: %v", err)
	}
	for _, trade := range trades {
		if trade.BuyOrderID == filledBid.ID {
			t.Fatalf("fully filled order %q matched again in trade %#v", filledBid.ID, trade)
		}
	}
}

func TestRandomizedOrderSequencesPreserveMatchingInvariants(t *testing.T) {
	cases := make([]struct {
		name string
		seed int64
	}, 100)
	for i := range cases {
		cases[i] = struct {
			name string
			seed int64
		}{
			name: fmt.Sprintf("seed-%03d", i),
			seed: int64(10_000 + i),
		}
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine, book := newTestEngine()
			rng := rand.New(rand.NewSource(tc.seed))
			orders := make([]*types.Order, 0, 32)

			for step := 0; step < 25; step++ {
				side := types.Buy
				if rng.Intn(2) == 1 {
					side = types.Sell
				}
				price := decimal.NewFromInt(int64(95 + rng.Intn(11)))
				quantity := decimal.NewFromInt(int64(1 + rng.Intn(5)))
				order := &types.Order{
					ID:       fmt.Sprintf("%s-order-%02d", tc.name, step),
					Symbol:   testSymbol,
					Side:     side,
					Type:     types.Limit,
					Price:    price,
					Quantity: quantity,
				}

				trades, err := engine.PlaceOrder(order)
				if err != nil {
					t.Fatalf("step %d place order: %v", step, err)
				}
				orders = append(orders, order)
				assertTradeInvariants(t, step, trades)
				assertOrderInvariants(t, step, orders)
				assertDepthInvariants(t, step, book.GetSnapshot())
			}
		})
	}
}

func newTestEngine() (*MatchingEngine, *orderbook.OrderBook) {
	book := orderbook.NewOrderBook(testSymbol, orderbook.Config{
		MaxDepth:       200,
		PriceDecimals:  2,
		VolumeDecimals: 8,
	})
	engine := NewMatchingEngine(EngineConfig{EnableShorting: true}, map[types.Symbol]*orderbook.OrderBook{
		testSymbol: book,
	})
	return engine, book
}

func testLimitOrder(id string, side types.OrderSide, price string, quantity string) *types.Order {
	return &types.Order{
		ID:       id,
		Symbol:   testSymbol,
		Side:     side,
		Type:     types.Limit,
		Price:    dec(price),
		Quantity: dec(quantity),
	}
}

func placeOrders(t *testing.T, engine *MatchingEngine, orders ...*types.Order) {
	t.Helper()
	for _, order := range orders {
		trades, err := engine.PlaceOrder(order)
		if err != nil {
			t.Fatalf("place resting order %q: %v", order.ID, err)
		}
		if len(trades) != 0 {
			t.Fatalf("resting order %q unexpectedly matched with %d trades", order.ID, len(trades))
		}
	}
}

func assertTradeSellOrderIDs(t *testing.T, trades []*types.Trade, want []string) {
	t.Helper()
	if len(trades) != len(want) {
		t.Fatalf("expected %d trades, got %d", len(want), len(trades))
	}
	for i, trade := range trades {
		if trade.SellOrderID != want[i] {
			t.Fatalf("trade %d sell order mismatch: got %q want %q", i, trade.SellOrderID, want[i])
		}
	}
}

func assertTradeBuyOrderIDs(t *testing.T, trades []*types.Trade, want []string) {
	t.Helper()
	if len(trades) != len(want) {
		t.Fatalf("expected %d trades, got %d", len(want), len(trades))
	}
	for i, trade := range trades {
		if trade.BuyOrderID != want[i] {
			t.Fatalf("trade %d buy order mismatch: got %q want %q", i, trade.BuyOrderID, want[i])
		}
	}
}

func assertTradeInvariants(t *testing.T, step int, trades []*types.Trade) {
	t.Helper()
	for i, trade := range trades {
		if trade.Quantity.LessThanOrEqual(decimal.Zero) {
			t.Fatalf("step %d trade %d has non-positive quantity %s", step, i, trade.Quantity)
		}
		if trade.Price.LessThanOrEqual(decimal.Zero) {
			t.Fatalf("step %d trade %d has non-positive price %s", step, i, trade.Price)
		}
		assertDecimalEqual(t, fmt.Sprintf("step %d trade %d quote quantity", step, i), trade.QuoteQty, trade.Price.Mul(trade.Quantity))
	}
}

func assertOrderInvariants(t *testing.T, step int, orders []*types.Order) {
	t.Helper()
	for _, order := range orders {
		if order.FilledQty.LessThan(decimal.Zero) {
			t.Fatalf("step %d order %q has negative filled quantity %s", step, order.ID, order.FilledQty)
		}
		if order.RemainingQty.LessThan(decimal.Zero) {
			t.Fatalf("step %d order %q has negative remaining quantity %s", step, order.ID, order.RemainingQty)
		}
		if order.FilledQty.GreaterThan(order.Quantity) {
			t.Fatalf("step %d order %q filled quantity %s exceeds original quantity %s", step, order.ID, order.FilledQty, order.Quantity)
		}
		if order.FilledQty.Add(order.RemainingQty).GreaterThan(order.Quantity) {
			t.Fatalf("step %d order %q filled+remaining %s exceeds original quantity %s", step, order.ID, order.FilledQty.Add(order.RemainingQty), order.Quantity)
		}
		if order.Status == types.Filled && !order.RemainingQty.Equal(decimal.Zero) {
			t.Fatalf("step %d filled order %q still has remaining quantity %s", step, order.ID, order.RemainingQty)
		}
	}
}

func assertDepthInvariants(t *testing.T, step int, snapshot *types.DepthUpdate) {
	t.Helper()
	for i, bid := range snapshot.Bids {
		if bid.Quantity.LessThanOrEqual(decimal.Zero) {
			t.Fatalf("step %d bid level %d has non-positive quantity %s", step, i, bid.Quantity)
		}
		if bid.Count <= 0 {
			t.Fatalf("step %d bid level %d has non-positive count %d", step, i, bid.Count)
		}
		if i > 0 && bid.Price.GreaterThan(snapshot.Bids[i-1].Price) {
			t.Fatalf("step %d bids out of price priority at level %d: %s > %s", step, i, bid.Price, snapshot.Bids[i-1].Price)
		}
	}
	for i, ask := range snapshot.Asks {
		if ask.Quantity.LessThanOrEqual(decimal.Zero) {
			t.Fatalf("step %d ask level %d has non-positive quantity %s", step, i, ask.Quantity)
		}
		if ask.Count <= 0 {
			t.Fatalf("step %d ask level %d has non-positive count %d", step, i, ask.Count)
		}
		if i > 0 && ask.Price.LessThan(snapshot.Asks[i-1].Price) {
			t.Fatalf("step %d asks out of price priority at level %d: %s < %s", step, i, ask.Price, snapshot.Asks[i-1].Price)
		}
	}
	if len(snapshot.Bids) > 0 && len(snapshot.Asks) > 0 && snapshot.Bids[0].Price.GreaterThanOrEqual(snapshot.Asks[0].Price) {
		t.Fatalf("step %d crossed book: best bid %s best ask %s", step, snapshot.Bids[0].Price, snapshot.Asks[0].Price)
	}
}

func assertDecimalEqual(t *testing.T, label string, got decimal.Decimal, want decimal.Decimal) {
	t.Helper()
	if !got.Equal(want) {
		t.Fatalf("%s: got %s want %s", label, got, want)
	}
}

func dec(value string) decimal.Decimal {
	result, err := decimal.NewFromString(value)
	if err != nil {
		panic(err)
	}
	return result
}
