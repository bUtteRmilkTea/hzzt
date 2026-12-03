// Package investments implements the five investment types with their
// type-specific fields, and the valuation engine (price, market value, cost
// basis, unrealized P/L, conversion to the space base currency).
package investments

import "github.com/JonathanRainee/hzzt/internal/platform/apperror"

// Asset types.
const (
	TypeCrypto     = "CRYPTO"
	TypeIDStock    = "ID_STOCK"
	TypeUSStock    = "US_STOCK"
	TypeMutualFund = "MUTUAL_FUND"
	TypeGlobalETF  = "GLOBAL_ETF"
)

// Account kinds (P18): the family of asset types an investment_accounts row may hold.
const (
	KindSecurities = "SECURITIES" // ID_STOCK, US_STOCK
	KindExchange   = "EXCHANGE"   // CRYPTO
	KindFunds      = "FUNDS"      // MUTUAL_FUND, GLOBAL_ETF
)

// KindForAssetType is the account kind an asset type belongs to.
func KindForAssetType(assetType string) (string, bool) {
	switch assetType {
	case TypeIDStock, TypeUSStock:
		return KindSecurities, true
	case TypeCrypto:
		return KindExchange, true
	case TypeMutualFund, TypeGlobalETF:
		return KindFunds, true
	default:
		return "", false
	}
}

// Price modes.
const (
	PriceModeAuto   = "AUTO"
	PriceModeManual = "MANUAL"
)

// Price sources reported by the valuation.
const (
	SourceMarket      = "MARKET"
	SourceManual      = "MANUAL"
	SourceManualValue = "MANUAL_VALUE"
)

// Quantity modes: how the client expresses the position size.
const (
	QuantityUnits = "QUANTITY" // client sends quantity
	QuantityLots  = "LOTS"     // quantity is derived: lots × LotSize
)

// LotSize is the number of shares in one Indonesian stock lot.
const LotSize = 100

// lotsScale is the most decimal places a lot count may have (0.5 lot = 50 shares).
const lotsScale = 1

// Error codes owned by this package (see plan Appendix B).
const (
	CodeAutoPriceNotSupported = "AUTO_PRICE_NOT_SUPPORTED"
	CodeInvestmentNotFound    = "INVESTMENT_NOT_FOUND"
	CodePriceModeNotAuto      = "PRICE_MODE_NOT_AUTO"

	// Warning codes of a valuation (not errors).
	CodeInstrumentNotFound = "INSTRUMENT_NOT_FOUND" // same value as marketdata.CodeInstrumentNotFound
	CodePriceNotLinked     = "PRICE_NOT_LINKED"
	CodePriceStale         = "PRICE_STALE"
	CodeManualValueOver    = "MANUAL_VALUE_OVERRIDES_MARKET"

	CodeInstrumentNotLinked = "INSTRUMENT_NOT_LINKED"
)

var (
	errInvestmentNF     = apperror.New(404, CodeInvestmentNotFound, "Investment not found")
	errAutoNotSupported = apperror.Unprocessable(CodeAutoPriceNotSupported, "This asset type does not support automatic pricing")
)

// FieldMeta describes one input field for dynamic forms.
type FieldMeta struct {
	Name     string   `json:"name" example:"network"`
	Label    string   `json:"label" example:"Network"`
	Kind     string   `json:"kind" enums:"TEXT,INTEGER,DECIMAL,DATE,ENUM"`
	Required bool     `json:"required"`
	Options  []string `json:"options,omitempty"`
}

// TypeMeta is the metadata the frontend uses to build the per-type form.
type TypeMeta struct {
	AssetType         string  `json:"assetType"`
	Label             string  `json:"label"`
	QuoteCurrency     *string `json:"quoteCurrency"` // null: chosen by the client (default: the space base currency)
	QuoteCurrencyFree bool    `json:"quoteCurrencyEditable"`
	SupportsAutoPrice bool    `json:"supportsAutoPrice"`
	QuantityMode      string  `json:"quantityMode" enums:"QUANTITY,LOTS"`
	// QuantityScale is the most decimal places a quantity may have (crypto 8, US stock 1, Indonesian stock whole shares with lots to 1 decimal, others 18).
	QuantityScale  int32        `json:"quantityScale" example:"8"`
	LotSize        *int         `json:"lotSize,omitempty"`
	SymbolRequired bool         `json:"symbolRequired"`
	DefaultIcon    string       `json:"defaultIcon"`
	Defaults       TypeDefaults `json:"defaults"`
	// DetailFields are the fields of the `details` object.
	DetailFields []FieldMeta `json:"detailFields"`
}

// TypeDefaults are the defaults applied when a field is omitted.
type TypeDefaults struct {
	PriceMode string `json:"priceMode"`
	Fees      string `json:"fees"`
}

// FundTypes are the allowed mutual fund types.
var FundTypes = []string{"MONEY_MARKET", "FIXED_INCOME", "EQUITY", "BALANCED", "OTHER"}

func sp(s string) *string { return &s }
func ip(i int) *int       { return &i }

// Metas is the static type metadata; it mirrors the per-type detail structs in inputs.go.
var Metas = []TypeMeta{
	{
		AssetType: TypeCrypto, Label: "Crypto", QuoteCurrency: sp("USD"), SupportsAutoPrice: true,
		QuantityMode: QuantityUnits, QuantityScale: 8, SymbolRequired: true, DefaultIcon: "🪙",
		DetailFields: []FieldMeta{
			{Name: "network", Label: "Network", Kind: "TEXT"},
		},
	},
	{
		AssetType: TypeIDStock, Label: "Indonesian stock", QuoteCurrency: sp("IDR"), SupportsAutoPrice: false,
		QuantityMode: QuantityLots, QuantityScale: 0, LotSize: ip(LotSize), SymbolRequired: true, DefaultIcon: "🇮🇩",
		DetailFields: []FieldMeta{
			{Name: "lots", Label: "Lots (up to 1 decimal)", Kind: "DECIMAL", Required: true},
		},
	},
	{
		AssetType: TypeUSStock, Label: "US stock", QuoteCurrency: sp("USD"), SupportsAutoPrice: true,
		QuantityMode: QuantityUnits, QuantityScale: 1, SymbolRequired: true, DefaultIcon: "🇺🇸",
		DetailFields: []FieldMeta{
			{Name: "exchange", Label: "Listing exchange", Kind: "TEXT", Required: true},
		},
	},
	{
		AssetType: TypeMutualFund, Label: "Mutual fund", QuoteCurrency: nil, QuoteCurrencyFree: true, SupportsAutoPrice: false,
		QuantityMode: QuantityUnits, QuantityScale: quantityScale, SymbolRequired: false, DefaultIcon: "💼",
		DetailFields: []FieldMeta{
			{Name: "fundManager", Label: "Fund manager", Kind: "TEXT"},
			{Name: "fundType", Label: "Fund type", Kind: "ENUM", Required: true, Options: FundTypes},
			{Name: "navDate", Label: "NAV date", Kind: "DATE"},
		},
	},
	{
		AssetType: TypeGlobalETF, Label: "Global ETF", QuoteCurrency: sp("USD"), SupportsAutoPrice: true,
		QuantityMode: QuantityUnits, QuantityScale: quantityScale, SymbolRequired: true, DefaultIcon: "🌐",
		DetailFields: []FieldMeta{
			{Name: "exchange", Label: "Listing exchange", Kind: "TEXT", Required: true},
			{Name: "expenseRatioPct", Label: "Expense ratio (%)", Kind: "DECIMAL"},
			{Name: "assetClass", Label: "Asset class", Kind: "TEXT"},
		},
	},
}

func init() {
	for i := range Metas {
		Metas[i].Defaults = TypeDefaults{PriceMode: PriceModeManual, Fees: "0"}
		if Metas[i].AssetType == TypeCrypto { // D-B4: priced by the market unless the client says otherwise
			Metas[i].Defaults.PriceMode = PriceModeAuto
		}
	}
}

// MetaFor returns the metadata of an asset type.
func MetaFor(assetType string) (TypeMeta, bool) {
	for _, m := range Metas {
		if m.AssetType == assetType {
			return m, true
		}
	}
	return TypeMeta{}, false
}

// QuantityScaleFor is the most decimal places a quantity of this asset type may have.
func QuantityScaleFor(assetType string) int32 {
	if m, ok := MetaFor(assetType); ok {
		return m.QuantityScale // ID_STOCK: whole shares (lots may carry one decimal, see lotsScale)
	}
	return quantityScale
}
