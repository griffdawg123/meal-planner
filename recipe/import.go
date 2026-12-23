package recipe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var (
	// ErrImportFailed identifies a network, HTTP status, or URL validation error during recipe import.
	ErrImportFailed = errors.New("recipe import failed")
	// ErrImportBlocked is returned when a recipe URL resolves to a private, loopback, or otherwise
	// disallowed network address.
	ErrImportBlocked = errors.New("recipe import blocked: disallowed address")
	// ErrNoRecipeMetadata is returned when a fetched page contains no usable Schema.org Recipe JSON-LD.
	ErrNoRecipeMetadata = errors.New("no Schema.org Recipe metadata found")
)

// ImportStatusError reports a non-2xx HTTP status returned by a remote recipe site.
type ImportStatusError struct {
	StatusCode int
}

func (e *ImportStatusError) Error() string {
	return fmt.Sprintf("recipe import failed: site returned HTTP %d", e.StatusCode)
}

func (e *ImportStatusError) Unwrap() error {
	return ErrImportFailed
}

const (
	defaultImportTimeout = 15 * time.Second
	maxImportBodyBytes   = 2 * 1024 * 1024
	maxImportRedirects   = 5
)

var (
	jsonLDScriptPattern = regexp.MustCompile(`(?is)<script\b[^>]*\btype\s*=\s*(?:["']application/ld\+json(?:\s*;[^"']*)?["']|application/ld\+json\b)[^>]*>(.*?)</script>`)
	attachedUnitPattern = regexp.MustCompile(`^(\d+(?:\.\d+)?)\s*([A-Za-z]+)$`)
	htmlTagPattern      = regexp.MustCompile(`<[^>]+>`)
	numberPattern       = regexp.MustCompile(`\d+`)
	cgnatPrefix         = netip.MustParsePrefix("100.64.0.0/10")
)

func newSafeImportClient() *http.Client {
	dialer := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: checkSafeRemoteAddr,
	}
	return &http.Client{
		Timeout: defaultImportTimeout,
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          10,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxImportRedirects {
				return fmt.Errorf("%w: too many redirects", ErrImportFailed)
			}
			if _, err := validateImportURL(req.URL.String()); err != nil {
				return fmt.Errorf("%w: disallowed redirect target", ErrImportBlocked)
			}
			return nil
		},
	}
}

func checkSafeRemoteAddr(_ string, address string, _ syscall.RawConn) error {
	ap, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: invalid address", ErrImportBlocked)
	}
	if !isPublicAddr(ap.Addr()) {
		return fmt.Errorf("%w: %s", ErrImportBlocked, ap.Addr().Unmap())
	}
	return nil
}

func isPublicAddr(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return false
	}
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return false
	}
	if addr.Is4() && cgnatPrefix.Contains(addr) {
		return false
	}
	return true
}

// ImportFromURL fetches rawURL and extracts a Recipe from its Schema.org JSON-LD metadata.
// When httpClient is nil, a bounded default client that blocks loopback, private, link-local,
// multicast, unspecified, and CGNAT addresses is used.
func ImportFromURL(ctx context.Context, rawURL string, httpClient *http.Client) (Recipe, error) {
	cleanedURL, err := validateImportURL(rawURL)
	if err != nil {
		return Recipe{}, err
	}

	client := httpClient
	if client == nil {
		client = newSafeImportClient()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cleanedURL, nil)
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: build request: %v", ErrImportFailed, err)
	}
	req.Header.Set("User-Agent", "MealPlanner/1.0 (+https://github.com/griffdawg123/meal-planner)")
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/ld+json;q=0.9,*/*;q=0.1")

	resp, err := client.Do(req)
	if err != nil {
		if errors.Is(err, ErrImportBlocked) {
			return Recipe{}, fmt.Errorf("%w: %w", ErrImportFailed, err)
		}
		return Recipe{}, fmt.Errorf("%w: could not fetch URL: %v", ErrImportFailed, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Recipe{}, &ImportStatusError{StatusCode: resp.StatusCode}
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxImportBodyBytes+1))
	if err != nil {
		return Recipe{}, fmt.Errorf("%w: read response: %v", ErrImportFailed, err)
	}
	if len(body) > maxImportBodyBytes {
		return Recipe{}, fmt.Errorf("%w: page is too large to import", ErrImportFailed)
	}

	return ParseFromHTML(cleanedURL, body)
}

func validateImportURL(rawURL string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("%w: URL must be a valid http or https address", ErrInvalidInput)
	}
	if parsed.User != nil {
		return "", fmt.Errorf("%w: URL must not contain credentials", ErrInvalidInput)
	}
	return parsed.String(), nil
}

// ParseFromHTML extracts the first usable Schema.org Recipe object from JSON-LD script tags in
// pageHTML and returns a validated Imported Recipe attributed to sourceURL.
func ParseFromHTML(sourceURL string, pageHTML []byte) (Recipe, error) {
	matches := jsonLDScriptPattern.FindAllSubmatch(pageHTML, -1)
	var lastErr error
	foundRecipeNode := false

	for _, m := range matches {
		raw := strings.TrimSpace(string(m[1]))
		if raw == "" {
			continue
		}
		var doc any
		if err := json.Unmarshal([]byte(raw), &doc); err != nil {
			continue
		}
		nodes := findRecipeNodes(doc)
		for _, node := range nodes {
			foundRecipeNode = true
			rec, err := decodeSchemaRecipe(sourceURL, node)
			if err == nil {
				return rec, nil
			}
			lastErr = err
		}
	}

	if foundRecipeNode && lastErr != nil {
		return Recipe{}, fmt.Errorf("%w: %v", ErrNoRecipeMetadata, lastErr)
	}
	return Recipe{}, ErrNoRecipeMetadata
}

func findRecipeNodes(doc any) []map[string]any {
	var out []map[string]any
	switch v := doc.(type) {
	case []any:
		for _, item := range v {
			out = append(out, findRecipeNodes(item)...)
		}
	case map[string]any:
		if hasRecipeType(v["@type"]) {
			out = append(out, v)
		}
		if graph, ok := v["@graph"]; ok {
			out = append(out, findRecipeNodes(graph)...)
		}
		if mainEntity, ok := v["mainEntity"]; ok {
			out = append(out, findRecipeNodes(mainEntity)...)
		}
	}
	return out
}

func hasRecipeType(raw any) bool {
	switch t := raw.(type) {
	case string:
		return isRecipeTypeName(t)
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && isRecipeTypeName(s) {
				return true
			}
		}
	}
	return false
}

func isRecipeTypeName(s string) bool {
	s = strings.TrimSpace(strings.ToLower(s))
	return s == "recipe" || strings.HasSuffix(s, "/recipe") || strings.HasSuffix(s, ":recipe")
}

func decodeSchemaRecipe(sourceURL string, node map[string]any) (Recipe, error) {
	title := cleanText(stringValue(node["name"]))
	description := cleanText(stringValue(node["description"]))
	portions := parseYieldPortions(node["recipeYield"])
	author := parseAuthor(node["author"])
	ingredients := parseSchemaIngredients(node["recipeIngredient"])
	if len(ingredients) == 0 {
		ingredients = parseSchemaIngredients(node["ingredients"])
	}
	instructions := parseSchemaInstructions(node["recipeInstructions"])
	satisfies := parseSchemaTags(node)

	rec := Recipe{
		Title:        title,
		Description:  description,
		Portions:     portions,
		Ingredients:  ingredients,
		Instructions: instructions,
		Satisfies:    satisfies,
		Source: Source{
			Type:      Imported,
			SourceURL: sourceURL,
			Author:    author,
		},
	}
	if err := rec.Validate(); err != nil {
		return Recipe{}, err
	}
	return rec, nil
}

func parseYieldPortions(raw any) int {
	switch v := raw.(type) {
	case float64:
		if int(v) >= 1 {
			return int(v)
		}
	case string:
		if n := firstPositiveInt(v); n > 0 {
			return n
		}
	case []any:
		for _, item := range v {
			if n := parseYieldPortions(item); n > 0 {
				return n
			}
		}
	}
	return 2
}

func firstPositiveInt(s string) int {
	match := numberPattern.FindString(s)
	if match == "" {
		return 0
	}
	n, err := strconv.Atoi(match)
	if err != nil || n < 1 {
		return 0
	}
	return n
}

func parseAuthor(raw any) string {
	switch v := raw.(type) {
	case string:
		return cleanText(v)
	case map[string]any:
		return cleanText(stringValue(v["name"]))
	case []any:
		var names []string
		for _, item := range v {
			if name := parseAuthor(item); name != "" {
				names = append(names, name)
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}

func parseSchemaIngredients(raw any) []Ingredient {
	var lines []string
	switch v := raw.(type) {
	case string:
		for _, line := range strings.Split(v, "\n") {
			if cleaned := cleanText(line); cleaned != "" {
				lines = append(lines, cleaned)
			}
		}
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				if cleaned := cleanText(s); cleaned != "" {
					lines = append(lines, cleaned)
				}
			}
		}
	}
	ingredients := make([]Ingredient, 0, len(lines))
	for _, line := range lines {
		ing := ParseIngredientLine(line)
		if ing.Validate() == nil {
			ingredients = append(ingredients, ing)
		}
	}
	return ingredients
}

func parseSchemaInstructions(raw any) []string {
	var steps []string
	switch v := raw.(type) {
	case string:
		for _, line := range strings.Split(v, "\n") {
			if cleaned := cleanText(line); cleaned != "" {
				steps = append(steps, cleaned)
			}
		}
	case []any:
		for _, item := range v {
			steps = append(steps, parseSchemaInstructions(item)...)
		}
	case map[string]any:
		if list, ok := v["itemListElement"]; ok {
			steps = append(steps, parseSchemaInstructions(list)...)
		} else if text := cleanText(stringValue(v["text"])); text != "" {
			steps = append(steps, text)
		} else if name := cleanText(stringValue(v["name"])); name != "" {
			steps = append(steps, name)
		}
	}
	return steps
}

func parseSchemaTags(node map[string]any) []string {
	var rawTags []string
	collect := func(v any) {
		switch x := v.(type) {
		case string:
			for _, part := range strings.Split(x, ",") {
				if cleaned := cleanSchemaTag(part); cleaned != "" {
					rawTags = append(rawTags, cleaned)
				}
			}
		case []any:
			for _, item := range x {
				if s, ok := item.(string); ok {
					if cleaned := cleanSchemaTag(s); cleaned != "" {
						rawTags = append(rawTags, cleaned)
					}
				}
			}
		}
	}
	collect(node["recipeCuisine"])
	collect(node["suitableForDiet"])
	return dedupeTrimmed(rawTags)
}

func cleanSchemaTag(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if idx := strings.LastIndex(s, "/"); idx >= 0 && strings.HasPrefix(strings.ToLower(s), "http") {
		s = s[idx+1:]
	}
	s = strings.TrimSuffix(s, "Diet")
	lower := strings.ToLower(strings.TrimSpace(s))
	switch lower {
	case "glutenfree":
		return "gluten-free"
	case "dairyfree", "lowlactose":
		return "dairy-free"
	case "lowcalorie":
		return "low-calorie"
	}
	return lower
}

func stringValue(raw any) string {
	if s, ok := raw.(string); ok {
		return s
	}
	return ""
}

func cleanText(s string) string {
	s = htmlTagPattern.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	return strings.Join(strings.Fields(s), " ")
}

var knownIngredientUnits = map[string]string{
	"g": "g", "gram": "g", "grams": "g",
	"kg": "kg", "kilogram": "kg", "kilograms": "kg",
	"mg": "mg",
	"oz": "oz", "ounce": "oz", "ounces": "oz",
	"lb": "lb", "lbs": "lb", "pound": "lb", "pounds": "lb",
	"ml": "ml", "milliliter": "ml", "milliliters": "ml", "millilitre": "ml", "millilitres": "ml",
	"l": "L", "liter": "L", "liters": "L", "litre": "L", "litres": "L",
	"tsp": "tsp", "teaspoon": "tsp", "teaspoons": "tsp",
	"tbsp": "tbsp", "tbs": "tbsp", "tablespoon": "tbsp", "tablespoons": "tbsp",
	"cup": "cup", "cups": "cup",
	"can": "can", "cans": "can", "tin": "tin", "tins": "tin",
	"clove": "clove", "cloves": "clove",
	"slice": "slice", "slices": "slice",
	"bunch": "bunch", "bunches": "bunch",
	"pinch": "pinch", "pinches": "pinch",
	"sprig": "sprig", "sprigs": "sprig",
	"stalk": "stalk", "stalks": "stalk",
	"packet": "packet", "packets": "packet", "pack": "pack", "packs": "pack",
	"jar": "jar", "jars": "jar", "bottle": "bottle", "bottles": "bottle",
	"piece": "piece", "pieces": "piece", "head": "head", "heads": "head",
}

var unicodeFractions = map[rune]string{
	'¼': "1/4",
	'½': "1/2",
	'¾': "3/4",
	'⅓': "1/3",
	'⅔': "2/3",
	'⅛': "1/8",
	'⅜': "3/8",
	'⅝': "5/8",
	'⅞': "7/8",
}

// ParseIngredientLine parses a free-text ingredient line such as "250 g spaghetti",
// "1 1/2 tbsp olive oil", "2 eggs", or "salt" into a structured Ingredient.
func ParseIngredientLine(line string) Ingredient {
	normalized := expandUnicodeFractions(strings.TrimSpace(line))
	fields := strings.Fields(normalized)
	if len(fields) == 0 {
		return Ingredient{}
	}

	// Split attached metric/imperial quantities such as "200g flour" into "200", "g", "flour".
	if m := attachedUnitPattern.FindStringSubmatch(fields[0]); m != nil && len(fields) > 1 {
		if _, ok := knownIngredientUnits[strings.ToLower(m[2])]; ok {
			fields = append([]string{m[1], m[2]}, fields[1:]...)
		}
	}

	qty, consumed := parseLeadingQuantity(fields)
	if consumed == 0 {
		return Ingredient{
			Name:     strings.Join(fields, " "),
			Quantity: 1,
		}
	}

	rest := fields[consumed:]
	if len(rest) == 0 {
		return Ingredient{
			Name:     strings.Join(fields, " "),
			Quantity: 1,
		}
	}

	unit := ""
	unitCandidate := strings.ToLower(strings.TrimRight(rest[0], ".,"))
	if canonical, ok := knownIngredientUnits[unitCandidate]; ok && len(rest) > 1 {
		unit = canonical
		rest = rest[1:]
		if len(rest) > 1 && strings.EqualFold(rest[0], "of") {
			rest = rest[1:]
		}
	}

	return Ingredient{
		Name:     strings.Join(rest, " "),
		Quantity: qty,
		Unit:     unit,
	}
}

func expandUnicodeFractions(s string) string {
	var b strings.Builder
	for _, r := range s {
		if frac, ok := unicodeFractions[r]; ok {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(frac)
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func parseLeadingQuantity(fields []string) (float64, int) {
	if len(fields) == 0 {
		return 0, 0
	}
	first, ok := parseNumberOrFraction(fields[0])
	if !ok || first <= 0 {
		return 0, 0
	}
	// Support mixed numbers like "1 1/2".
	if len(fields) >= 2 && strings.Contains(fields[1], "/") {
		if frac, ok := parseFraction(fields[1]); ok && frac > 0 {
			return first + frac, 2
		}
	}
	return first, 1
}

func parseNumberOrFraction(token string) (float64, bool) {
	if strings.Contains(token, "/") {
		return parseFraction(token)
	}
	// Handle ranges like "2-3" by taking the first number.
	if idx := strings.IndexAny(token, "-–"); idx > 0 {
		token = token[:idx]
	}
	v, err := strconv.ParseFloat(token, 64)
	if err != nil || !(v > 0) {
		return 0, false
	}
	return v, true
}

func parseFraction(token string) (float64, bool) {
	parts := strings.Split(token, "/")
	if len(parts) != 2 {
		return 0, false
	}
	num, err1 := strconv.ParseFloat(parts[0], 64)
	den, err2 := strconv.ParseFloat(parts[1], 64)
	if err1 != nil || err2 != nil || !(num > 0) || !(den > 0) {
		return 0, false
	}
	return num / den, true
}
