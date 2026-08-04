// Package category groups Binance base assets into coarse sectors so a scan
// can be filtered or ranked by them — most usefully to surface platform (L1
// and L2) coins ahead of the long tail.
//
// The mapping is hand curated and deliberately incomplete: anything unknown
// falls back to Other rather than being guessed at. Add new listings to the
// slices below.
package category

import (
	"fmt"
	"sort"
	"strings"
)

// Category is a coarse sector for a base asset.
type Category string

const (
	// Platform covers layer-1 and layer-2 chains — the "coin nền tảng".
	Platform Category = "platform"
	// DeFi covers DEXes, lending, liquid staking and derivatives protocols.
	DeFi Category = "defi"
	// Infra covers oracles, bridges, storage, indexing and zk tooling.
	Infra Category = "infra"
	// AI covers AI and decentralised compute projects.
	AI Category = "ai"
	// Gaming covers gaming, metaverse and NFT tokens.
	Gaming Category = "gaming"
	// Meme covers memecoins.
	Meme Category = "meme"
	// Stock covers Binance's tokenised equities and ETFs (NVDAB, SPYB, ...).
	Stock Category = "stock"
	// Stablecoin covers fiat-pegged assets.
	Stablecoin Category = "stablecoin"
	// Other is everything not classified yet.
	Other Category = "other"
)

// ranked lists categories from highest to lowest priority. Platform first is
// the whole point of this package.
var ranked = []Category{Platform, DeFi, Infra, AI, Gaming, Meme, Stock, Other, Stablecoin}

var rankOf = func() map[Category]int {
	m := make(map[Category]int, len(ranked))
	for i, c := range ranked {
		m[c] = i
	}
	return m
}()

// Rank returns the sort priority; lower sorts first.
func (c Category) Rank() int {
	if r, ok := rankOf[c]; ok {
		return r
	}
	return rankOf[Other]
}

// String returns the category slug.
func (c Category) String() string { return string(c) }

// All returns every category in priority order.
func All() []Category { return append([]Category(nil), ranked...) }

// Parse converts a CLI or query value into a Category.
func Parse(s string) (Category, error) {
	c := Category(strings.ToLower(strings.TrimSpace(s)))
	if _, ok := rankOf[c]; ok {
		return c, nil
	}
	names := make([]string, 0, len(ranked))
	for _, r := range ranked {
		names = append(names, string(r))
	}
	sort.Strings(names)
	return "", fmt.Errorf("unknown category %q (want one of %s)", s, strings.Join(names, ", "))
}

// ParseList converts a comma-separated list of categories.
func ParseList(s string) ([]Category, error) {
	var out []Category
	for _, part := range strings.Split(s, ",") {
		if strings.TrimSpace(part) == "" {
			continue
		}
		c, err := Parse(part)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// Of returns the category of a base asset such as "BTC" or "NVDAB".
func Of(baseAsset string) Category {
	if c, ok := index[strings.ToUpper(strings.TrimSpace(baseAsset))]; ok {
		return c
	}
	return Other
}

var index = func() map[string]Category {
	m := make(map[string]Category, 512)
	for cat, assets := range members {
		for _, a := range assets {
			m[a] = cat
		}
	}
	return m
}()

// members is the curated mapping. An asset listed twice would be a bug; the
// last write wins, so keep each asset in exactly one slice.
var members = map[Category][]string{
	Platform: {
		// Established layer 1s.
		"BTC", "ETH", "BNB", "SOL", "ADA", "AVAX", "DOT", "ATOM", "NEAR", "TRX",
		"XRP", "LTC", "BCH", "ETC", "XLM", "ALGO", "EGLD", "XTZ", "HBAR", "ICP",
		"APT", "SUI", "SEI", "INJ", "TIA", "CELO", "ONE", "KAVA", "ZIL", "QTUM",
		"NEO", "ONT", "IOTA", "VET", "DASH", "ZEC", "ZEN", "DCR", "RVN", "DGB",
		"LSK", "ARK", "ICX", "IOST", "ONG", "HIVE", "STEEM", "SC", "XEC", "KAIA",
		"MINA", "ROSE", "ASTR", "GLMR", "MOVR", "CFX", "CKB", "KSM", "S", "XNO",
		"STRAX", "PIVX", "SCRT", "OSMO", "THETA", "TFUEL", "FLOW", "LUNA", "LUNC",
		"POLYX", "DYM", "SAGA", "BTTC", "WAXP", "HOLO", "NOM", "EPIC", "QKC",
		// Layer 2s and scaling.
		"POL", "ARB", "OP", "STRK", "ZK", "MANTA", "METIS", "IMX", "SKL", "SCR",
		"LINEA", "MOVE", "TAIKO", "MEGA", "OPN",
		// Newer chains.
		"BERA", "PLUME", "SOPH", "0G", "INIT", "SOMI", "XPL", "HEMI", "LAYER",
		"FOGO", "MMT", "MIRA", "ALLO", "GRAM", "VIC", "ERA", "U", "NIL", "MET",
	},
	DeFi: {
		"UNI", "AAVE", "CAKE", "CRV", "COMP", "SNX", "SUSHI", "1INCH", "LDO",
		"RPL", "PENDLE", "DYDX", "GMX", "JOE", "RAY", "ORCA", "CETUS", "AERO",
		"VELODROME", "MORPHO", "EUL", "LISTA", "ETHFI", "EIGEN", "SOLV", "JTO",
		"JUP", "CVX", "YFI", "LQTY", "SPELL", "QUICK", "DODO", "BNT", "KMNO",
		"DEXE", "USUAL", "RESOLV", "SYRUP", "HAEDAL", "AVNT", "XVS", "GNS",
		"SKY", "BB", "NEXO", "ONDO", "CFG", "HUMA", "TURTLE", "KERNEL", "SXT",
		"BANK", "EDEN", "PUMP", "ASTER", "WLFI", "FF", "OPEN", "SYN", "STO",
		// Wrapped and liquid-staked assets trade with their protocol.
		"WBTC", "WBETH", "BNSOL", "PAXG", "XAUT",
	},
	Infra: {
		"LINK", "PYTH", "BAND", "API3", "TRB", "GRT", "FIL", "AR", "STORJ",
		"ZRO", "W", "AXL", "CELR", "ALT", "T", "SSV", "ANKR", "REQ", "PROM",
		"PROVE", "ZKC", "ZKP", "QNT", "GLM", "POWR", "NMR", "UMA", "OGN",
		"CTSI", "COTI", "RLC", "IQ", "DIA", "PHA", "ACX", "RIF", "WCT", "NXPC",
		"HFT", "ID", "ENS", "AXTIB", "SIGN", "SPK", "TNSR", "LA", "AT", "2Z",
		"ZAMA", "BREV", "ENSO", "OPG", "ESP", "RE", "TREE", "CHIP", "NEWT",
	},
	AI: {
		"FET", "TAO", "RENDER", "IO", "AIXBT", "ARKM", "WLD", "CGPT", "AI",
		"KITE", "SAPIEN", "AIGENSYN", "SAHARA", "VANA", "ROBO", "GENIUS",
		"COOKIE", "AWE", "SENT", "NIGHT", "TOWNS", "PARTI", "HYPER",
	},
	Gaming: {
		"AXS", "SAND", "MANA", "GALA", "ENJ", "ILV", "YGG", "PIXEL", "ALICE",
		"TLM", "BIGTIME", "PYR", "MAGIC", "GMT", "XAI", "ACE", "ANIME", "GUN",
		"CATI", "MBL", "SLP", "PORTAL", "APE", "BLUR", "RARE", "ME", "AGLD",
		"SUPER", "BEAMX", "C98", "CHR", "TKO", "VANRY", "PORTO", "LAZIO",
		"SANTOS", "JUV", "ACM", "BAR", "PSG", "CITY", "ASR", "ATM", "OG",
		"ALPINE", "BAND2", "MAV", "SHELL", "BABY", "MITO", "KAT", "DOLO",
	},
	Meme: {
		"DOGE", "SHIB", "PEPE", "FLOKI", "BONK", "WIF", "BOME", "MEME", "NEIRO",
		"PNUT", "ACT", "HMSTR", "DOGS", "1000SATS", "1000CAT", "1000CHEEMS",
		"1MBABYDOGE", "BROCCOLI714", "MUBARAK", "TUT", "BANANA", "BANANAS31",
		"TRUMP", "PENGU", "TST", "GIGGLE", "PEOPLE", "TURBO", "WIN", "ORDI",
		"MUBARAK2", "币安人生", "BEB", "YB", "ZBT", "GPS", "HOME", "F", "G",
	},
	Stock: {
		"AAPLB", "MSFTB", "NVDAB", "TSLAB", "AMZNB", "GOOGLB", "METAB", "SPYB",
		"QQQB", "TQQQB", "SOXLB", "SOXSB", "SMHB", "AMDB", "AVGOB", "INTCB",
		"QCOMB", "MRVLB", "MUB", "MUUB", "IBMB", "ORCLB", "PLTRB", "MSTRB",
		"COINB", "HOODB", "CRCLB", "CRWVB", "NBISB", "BABAB", "TSMB", "DELLB",
		"PYPLB", "AMATB", "ARMB", "AAOIB", "CBRSB", "DRAMB", "EWYB", "FLNCB",
		"GLWB", "GSB", "INTWB", "KORUB", "LITEB", "MVLLB", "NOKB", "RKLBB",
		"SKHYB", "SNDKB", "SNXXB", "SPCXB", "WDCB", "QNTB", "KGST",
	},
	Stablecoin: {
		"USDT", "USDC", "BUSD", "FDUSD", "TUSD", "DAI", "USDP", "PAX", "UST",
		"USTC", "EUR", "EURI", "GBP", "AEUR", "USD1", "USDE", "USDS", "FRAX",
		"RLUSD", "XUSD", "BFUSD",
	},
}
