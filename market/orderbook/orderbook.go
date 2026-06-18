package orderbook

import (
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"github.com/tent-of-trials/market/types"
)

type Config struct {
	MaxDepth       int
	PriceDecimals  int32
	VolumeDecimals int32
}

type OrderBook struct {
	mu        sync.RWMutex
	symbol    types.Symbol
	config    Config
	bids      []*types.Level
	asks      []*types.Level
	bidOrders []*types.Order
	askOrders []*types.Order
	orders    map[string]*types.Order
	sequence  uint64
	updatedAt time.Time
	closed    bool
}

func NewOrderBook(symbol types.Symbol, config Config) *OrderBook {
	return &OrderBook{
		symbol:    symbol,
		config:    config,
		bids:      make([]*types.Level, 0, config.MaxDepth),
		asks:      make([]*types.Level, 0, config.MaxDepth),
		bidOrders: make([]*types.Order, 0, config.MaxDepth),
		askOrders: make([]*types.Order, 0, config.MaxDepth),
		orders:    make(map[string]*types.Order),
		sequence:  0,
	}
}

func (ob *OrderBook) AddOrder(order *types.Order) ([]*types.Trade, error) {
	ob.mu.Lock()
	defer ob.mu.Unlock()

	if ob.closed {
		return nil, ErrBookClosed
	}

	if order.ID == "" {
		order.ID = uuid.New().String()
	}

	now := time.Now()
	order.CreatedAt = now
	order.UpdatedAt = now
	order.Status = types.New
	if order.RemainingQty.LessThanOrEqual(decimal.Zero) {
		order.RemainingQty = order.Quantity.Sub(order.FilledQty)
	}
	if order.RemainingQty.LessThan(decimal.Zero) {
		order.RemainingQty = decimal.Zero
	}
	order.LeavesQty = order.RemainingQty

	trades := make([]*types.Trade, 0)
	if order.Side == types.Buy {
		trades = append(trades, ob.matchBuy(order)...)
	} else {
		trades = append(trades, ob.matchSell(order)...)
	}

	if order.RemainingQty.GreaterThan(decimal.Zero) && order.Type == types.Limit && order.TimeInForce != types.IOC {
		if order.FilledQty.GreaterThan(decimal.Zero) {
			order.Status = types.PartiallyFilled
		} else {
			order.Status = types.New
		}

		ob.orders[order.ID] = order
		if order.Side == types.Buy {
			ob.bidOrders = insertOrder(ob.bidOrders, order, true)
		} else {
			ob.askOrders = insertOrder(ob.askOrders, order, false)
		}
	} else {
		if order.FilledQty.GreaterThan(decimal.Zero) && order.RemainingQty.Equal(decimal.Zero) {
			order.Status = types.Filled
		} else if order.FilledQty.GreaterThan(decimal.Zero) {
			order.Status = types.PartiallyFilled
		} else {
			order.Status = types.Cancelled
		}
	}

	ob.updatedAt = time.Now()
	ob.sequence++
	ob.rebuildLevels()
	return trades, nil
}

func (ob *OrderBook) CancelOrder(orderID string) error {
	ob.mu.Lock()
	defer ob.mu.Unlock()

	if ob.closed {
		return ErrBookClosed
	}

	order, exists := ob.orders[orderID]
	if !exists {
		return ErrOrderNotFound
	}

	order.Status = types.Cancelled
	order.UpdatedAt = time.Now()
	delete(ob.orders, orderID)

	if order.Side == types.Buy {
		ob.bidOrders = removeOrderByID(ob.bidOrders, orderID)
	} else {
		ob.askOrders = removeOrderByID(ob.askOrders, orderID)
	}

	ob.updatedAt = time.Now()
	ob.rebuildLevels()
	return nil
}

func (ob *OrderBook) GetBids() []*types.Level {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	result := make([]*types.Level, len(ob.bids))
	copy(result, ob.bids)
	return result
}

func (ob *OrderBook) GetAsks() []*types.Level {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	result := make([]*types.Level, len(ob.asks))
	copy(result, ob.asks)
	return result
}

func (ob *OrderBook) GetSnapshot() *types.DepthUpdate {
	ob.mu.RLock()
	defer ob.mu.RUnlock()

	bids := make([]types.Level, len(ob.bids))
	for i, l := range ob.bids {
		if l != nil {
			bids[i] = *l
		}
	}

	asks := make([]types.Level, len(ob.asks))
	for i, l := range ob.asks {
		if l != nil {
			asks[i] = *l
		}
	}

	return &types.DepthUpdate{
		Symbol:    ob.symbol,
		Bids:      bids,
		Asks:      asks,
		Timestamp: time.Now().UnixMilli(),
	}
}

func (ob *OrderBook) Close() {
	ob.mu.Lock()
	defer ob.mu.Unlock()
	ob.closed = true
	ob.bids = nil
	ob.asks = nil
	ob.bidOrders = nil
	ob.askOrders = nil
	ob.orders = nil
}

var (
	ErrBookClosed    = &BookError{"order book is closed"}
	ErrOrderNotFound = &BookError{"order not found"}
)

type BookError struct {
	message string
}

func (e *BookError) Error() string {
	return e.message
}

func (ob *OrderBook) matchBuy(order *types.Order) []*types.Trade {
	trades := make([]*types.Trade, 0)
	activeAsks := ob.askOrders[:0]
	for _, resting := range ob.askOrders {
		if order.RemainingQty.GreaterThan(decimal.Zero) && canMatch(order, resting) {
			quantity := minDecimal(order.RemainingQty, resting.RemainingQty)
			if quantity.GreaterThan(decimal.Zero) {
				trade := newTrade(ob.symbol, order.ID, resting.ID, resting.Price, quantity, types.Buy, false)
				applyFill(order, resting.Price, quantity)
				applyFill(resting, resting.Price, quantity)
				trades = append(trades, trade)
			}
		}

		if resting.RemainingQty.GreaterThan(decimal.Zero) {
			activeAsks = append(activeAsks, resting)
		} else {
			delete(ob.orders, resting.ID)
		}
	}
	ob.askOrders = activeAsks
	return trades
}

func (ob *OrderBook) matchSell(order *types.Order) []*types.Trade {
	trades := make([]*types.Trade, 0)
	activeBids := ob.bidOrders[:0]
	for _, resting := range ob.bidOrders {
		if order.RemainingQty.GreaterThan(decimal.Zero) && canMatch(order, resting) {
			quantity := minDecimal(order.RemainingQty, resting.RemainingQty)
			if quantity.GreaterThan(decimal.Zero) {
				trade := newTrade(ob.symbol, resting.ID, order.ID, resting.Price, quantity, types.Sell, true)
				applyFill(order, resting.Price, quantity)
				applyFill(resting, resting.Price, quantity)
				trades = append(trades, trade)
			}
		}

		if resting.RemainingQty.GreaterThan(decimal.Zero) {
			activeBids = append(activeBids, resting)
		} else {
			delete(ob.orders, resting.ID)
		}
	}
	ob.bidOrders = activeBids
	return trades
}

func canMatch(taker *types.Order, resting *types.Order) bool {
	if resting.Status == types.Cancelled || resting.Status == types.Filled {
		return false
	}
	if taker.Type == types.Market {
		return true
	}
	if taker.Type != types.Limit {
		return false
	}
	if taker.Side == types.Buy {
		return taker.Price.GreaterThanOrEqual(resting.Price)
	}
	return taker.Price.LessThanOrEqual(resting.Price)
}

func newTrade(symbol types.Symbol, buyOrderID string, sellOrderID string, price decimal.Decimal, quantity decimal.Decimal, takerSide types.OrderSide, buyerMaker bool) *types.Trade {
	return &types.Trade{
		Symbol:       symbol,
		BuyOrderID:   buyOrderID,
		SellOrderID:  sellOrderID,
		Price:        price,
		Quantity:     quantity,
		QuoteQty:     price.Mul(quantity),
		TakerSide:    takerSide,
		Timestamp:    time.Now(),
		IsBuyerMaker: buyerMaker,
	}
}

func applyFill(order *types.Order, price decimal.Decimal, quantity decimal.Decimal) {
	order.FilledQty = order.FilledQty.Add(quantity)
	order.RemainingQty = order.RemainingQty.Sub(quantity)
	if order.RemainingQty.LessThan(decimal.Zero) {
		order.RemainingQty = decimal.Zero
	}
	order.LeavesQty = order.RemainingQty
	order.CumQuoteQty = order.CumQuoteQty.Add(price.Mul(quantity))
	if order.FilledQty.GreaterThan(decimal.Zero) {
		order.AvgPrice = order.CumQuoteQty.Div(order.FilledQty)
	}
	if order.RemainingQty.Equal(decimal.Zero) {
		order.Status = types.Filled
	} else {
		order.Status = types.PartiallyFilled
	}
	order.UpdatedAt = time.Now()
}

func minDecimal(a decimal.Decimal, b decimal.Decimal) decimal.Decimal {
	if a.LessThan(b) {
		return a
	}
	return b
}

func insertOrder(orders []*types.Order, order *types.Order, desc bool) []*types.Order {
	orders = append(orders, order)
	sort.SliceStable(orders, func(i, j int) bool {
		if desc {
			return orders[i].Price.GreaterThan(orders[j].Price)
		}
		return orders[i].Price.LessThan(orders[j].Price)
	})
	return orders
}

func removeOrderByID(orders []*types.Order, orderID string) []*types.Order {
	for i, order := range orders {
		if order.ID == orderID {
			return append(orders[:i], orders[i+1:]...)
		}
	}
	return orders
}

func (ob *OrderBook) rebuildLevels() {
	ob.bids = aggregateLevels(ob.bidOrders, true, ob.config.MaxDepth)
	ob.asks = aggregateLevels(ob.askOrders, false, ob.config.MaxDepth)
}

func aggregateLevels(orders []*types.Order, desc bool, maxDepth int) []*types.Level {
	levels := make([]*types.Level, 0, len(orders))
	byPrice := make(map[string]*types.Level)
	for _, order := range orders {
		if order.RemainingQty.LessThanOrEqual(decimal.Zero) {
			continue
		}
		key := order.Price.String()
		level, exists := byPrice[key]
		if !exists {
			level = &types.Level{
				Price:    order.Price,
				Quantity: decimal.Zero,
				Count:    0,
			}
			byPrice[key] = level
			levels = append(levels, level)
		}
		level.Quantity = level.Quantity.Add(order.RemainingQty)
		level.Count++
	}

	sort.Slice(levels, func(i, j int) bool {
		if desc {
			return levels[i].Price.GreaterThan(levels[j].Price)
		}
		return levels[i].Price.LessThan(levels[j].Price)
	})
	if maxDepth > 0 && len(levels) > maxDepth {
		return levels[:maxDepth]
	}
	return levels
}
