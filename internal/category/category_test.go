package category

import "testing"

func TestOf(t *testing.T) {
	cases := map[string]Category{
		"BTC":        Platform,
		"ETH":        Platform,
		"SOL":        Platform,
		"ARB":        Platform, // layer 2 counts as platform
		"UNI":        DeFi,
		"LINK":       Infra,
		"TAO":        AI,
		"AXS":        Gaming,
		"PEPE":       Meme,
		"NVDAB":      Stock,
		"USDC":       Stablecoin,
		"btc":        Platform, // case insensitive
		" ETH ":      Platform, // trimmed
		"NOSUCHCOIN": Other,
	}
	for asset, want := range cases {
		if got := Of(asset); got != want {
			t.Errorf("Of(%q) = %q, want %q", asset, got, want)
		}
	}
}

func TestPlatformOutranksEverything(t *testing.T) {
	for _, c := range All() {
		if c == Platform {
			continue
		}
		if Platform.Rank() >= c.Rank() {
			t.Errorf("platform (rank %d) should outrank %s (rank %d)", Platform.Rank(), c, c.Rank())
		}
	}
}

func TestRanksAreUnique(t *testing.T) {
	seen := map[int]Category{}
	for _, c := range All() {
		if other, dup := seen[c.Rank()]; dup {
			t.Errorf("%s and %s share rank %d", c, other, c.Rank())
		}
		seen[c.Rank()] = c
	}
	if got := Category("nonsense").Rank(); got != Other.Rank() {
		t.Errorf("unknown category rank = %d, want Other's %d", got, Other.Rank())
	}
}

// An asset in two slices would silently take whichever category the map
// iteration happened to write last.
func TestNoAssetIsListedTwice(t *testing.T) {
	seen := map[string]Category{}
	for cat, assets := range members {
		for _, a := range assets {
			if other, dup := seen[a]; dup {
				t.Errorf("%q is listed in both %s and %s", a, other, cat)
			}
			seen[a] = cat
		}
	}
}

func TestParse(t *testing.T) {
	if c, err := Parse("PLATFORM"); err != nil || c != Platform {
		t.Errorf("Parse(PLATFORM) = %q, %v", c, err)
	}
	if _, err := Parse("layer1"); err == nil {
		t.Error("want an error for an unknown category")
	}
}

func TestParseList(t *testing.T) {
	got, err := ParseList("platform, defi ,")
	if err != nil {
		t.Fatalf("ParseList: %v", err)
	}
	if len(got) != 2 || got[0] != Platform || got[1] != DeFi {
		t.Errorf("got %v, want [platform defi]", got)
	}
	if got, err := ParseList(""); err != nil || got != nil {
		t.Errorf("empty list should parse to nil: %v, %v", got, err)
	}
	if _, err := ParseList("platform,nope"); err == nil {
		t.Error("want an error when one entry is invalid")
	}
}
