package trengy

// Checks that methods, fields, statuses, error codes and the refusal table of this library match openapi.json.
// Uses the copy in testdata; set TRENGY_LIVE_SPEC=1 to check against https://trengy.io/api/v1/openapi.json.

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func loadSpec(t *testing.T) map[string]any {
	t.Helper()
	var raw []byte
	if os.Getenv("TRENGY_LIVE_SPEC") == "1" {
		client := &http.Client{Timeout: 20 * time.Second}
		response, err := client.Get("https://trengy.io/api/v1/openapi.json")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		raw, err = io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
	} else {
		var err error
		if raw, err = os.ReadFile("testdata/openapi.json"); err != nil {
			t.Fatal(err)
		}
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

func obj(v any, keys ...string) map[string]any {
	m, _ := v.(map[string]any)
	for _, k := range keys {
		m, _ = m[k].(map[string]any)
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func TestSpecMethods(t *testing.T) {
	spec := loadSpec(t)
	current := map[string]bool{}
	for path, operations := range obj(spec, "paths") {
		for method, op := range operations.(map[string]any) {
			if deprecated, _ := op.(map[string]any)["deprecated"].(bool); !deprecated {
				current[strings.ToUpper(method)+" "+path] = true
			}
		}
	}
	delete(current, "POST /account/recharge-address/regenerate")
	source, _ := os.ReadFile("client.go")
	used := map[string]bool{}
	for _, m := range regexp.MustCompile(`"(GET|POST)", (?:fmt\.Sprintf\()?"([^"]+)"`).FindAllStringSubmatch(string(source), -1) {
		path := strings.NewReplacer("/energy/order/api/%d", "/energy/order/api/{id}").Replace(m[2])
		if path == "/energy/order/" {
			path = "/energy/order/{depositHash}"
		}
		used[m[1]+" "+path] = true
	}
	if !reflect.DeepEqual(sortedKeys(used), sortedKeys(current)) {
		t.Fatalf("used %v\nspec %v", sortedKeys(used), sortedKeys(current))
	}
	for _, op := range []string{"POST /energy/order/{depositHash}/claim", "GET /prices", "POST /account/recharge-address/regenerate"} {
		if used[op] {
			t.Fatal(op)
		}
	}
}

func jsonFields(t reflect.Type) []string {
	var names []string
	for i := 0; i < t.NumField(); i++ {
		name := strings.Split(t.Field(i).Tag.Get("json"), ",")[0]
		if name != "" && name != "-" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func TestSpecResponseTypes(t *testing.T) {
	schemas := obj(loadSpec(t), "components", "schemas")
	types := map[string]any{
		"EnergyInfo": EnergyInfo{}, "DepositOrder": DepositOrder{}, "CreateOrderResponse": CreateOrderResponse{},
		"ApiOrder": APIOrder{}, "RechargeAddress": RechargeAddress{}, "AccountInfo": AccountInfo{}, "AccountBalance": AccountBalance{},
		"OrdersResponse": OrdersResponse{}, "OrdersPage": OrdersPage{}, "QuoteResponse": QuoteResponse{}, "BusinessError": BusinessError{},
	}
	for name, value := range types {
		want := sortedKeys(obj(schemas, name, "properties"))
		if got := jsonFields(reflect.TypeOf(value)); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: %v, spec %v", name, got, want)
		}
	}
	quoteItem := obj(obj(schemas, "QuoteResponse", "properties", "items")["items"], "properties")
	if got := jsonFields(reflect.TypeOf(QuoteItem{})); !reflect.DeepEqual(got, sortedKeys(quoteItem)) {
		t.Fatal(got)
	}
	batchItem := obj(obj(schemas, "BatchRequest", "properties", "items")["items"], "properties")
	if got := jsonFields(reflect.TypeOf(BatchItem{})); !reflect.DeepEqual(got, sortedKeys(batchItem)) {
		t.Fatal(got)
	}
	request := obj(schemas, "CreateOrderRequest", "properties")
	for _, name := range jsonFields(reflect.TypeOf(orderBody{})) {
		if request[name] == nil {
			t.Fatal(name)
		}
	}
	eq(t, request["clientOrderId"].(map[string]any)["maxLength"].(float64), 64)
	eq(t, obj(schemas, "BatchRequest", "properties", "items")["maxItems"].(float64), 20)
}

func TestSpecErrorCodesStatusesAndKey(t *testing.T) {
	spec := loadSpec(t)
	schemas := obj(spec, "components", "schemas")
	description := obj(schemas, "BusinessError", "properties", "code")["description"].(string)
	documented := map[string]bool{}
	for _, code := range regexp.MustCompile(`\b[a-z]+(?:_[a-z]+)+\b|\bforbidden\b`).FindAllString(description, -1) {
		documented[code] = true
	}
	mine := map[string]bool{}
	for _, code := range ErrorCodes {
		mine[code] = true
	}
	if !reflect.DeepEqual(sortedKeys(mine), sortedKeys(documented)) {
		t.Fatal(sortedKeys(documented))
	}
	statuses := obj(schemas, "ApiOrder", "properties", "status")["description"].(string)
	for _, status := range append([]string{"Created", "Pending"}, DepositOrderFinalStatuses...) {
		if !strings.Contains(statuses, status) {
			t.Fatal(status)
		}
	}
	if !strings.Contains(statuses, "Treat any other value as not final") {
		t.Fatal("final status rule changed")
	}
	scheme := obj(spec, "components", "securitySchemes", "ApiKey")
	eq(t, scheme["in"].(string), "header")
	eq(t, scheme["name"].(string), "X-Api-Key")
	eq(t, spec["servers"].([]any)[0].(map[string]any)["url"].(string), DefaultBaseURL)
}

// contractTable is the refusal table openapi.json describes for one purchase method: nil - by status.
func contractTable(t *testing.T, spec map[string]any, operationID string) map[int][]string {
	description := obj(spec, "components", "schemas", "BusinessError", "properties", "code")["description"].(string)
	codes := regexp.MustCompile(`\b[a-z][a-z_]*\b`).FindAllString(strings.SplitN(description, ". ", 2)[0], -1)
	named := func(text string) []string {
		var out []string
		for _, code := range codes {
			if regexp.MustCompile(`\b` + code + `\b`).MatchString(text) {
				out = append(out, code)
			}
		}
		sort.Strings(out)
		return out
	}
	elsewhere := map[string]bool{}
	var operation map[string]any
	for _, operations := range obj(spec, "paths") {
		for _, candidate := range operations.(map[string]any) {
			op, ok := candidate.(map[string]any)
			if !ok || op["responses"] == nil {
				continue
			}
			if op["operationId"] == operationID {
				operation = op
			}
			for status, response := range obj(op, "responses") {
				if status != "400" {
					text, _ := response.(map[string]any)["description"].(string)
					for _, code := range named(text) {
						elsewhere[code] = true
					}
				}
			}
		}
	}
	if operation == nil {
		t.Fatal(operationID)
	}
	table := map[int][]string{}
	for status, response := range obj(operation, "responses") {
		if status == "200" {
			continue
		}
		types := sortedKeys(obj(response, "content"))
		number, _ := strconv.Atoi(status)
		switch status {
		case "401":
			table[401] = nil
		case "400":
			if !reflect.DeepEqual(types, []string{jsonType, problem}) {
				t.Fatal(types)
			}
			var codes400 []string
			for _, code := range codes {
				if !elsewhere[code] {
					codes400 = append(codes400, code)
				}
			}
			sort.Strings(codes400)
			table[400] = codes400
		default:
			if !reflect.DeepEqual(types, []string{jsonType}) {
				t.Fatal(types)
			}
			text, _ := response.(map[string]any)["description"].(string)
			table[number] = named(text)
		}
	}
	return table
}

func TestRefusalTableMatchesOpenAPI(t *testing.T) {
	spec := loadSpec(t)
	mine := map[int][]string{}
	for status, codes := range purchaseRefusals {
		if codes == nil {
			mine[status] = nil
			continue
		}
		sorted := append([]string(nil), codes...)
		sort.Strings(sorted)
		mine[status] = sorted
	}
	for _, operation := range []string{"createOrder", "createOrders"} {
		if got := contractTable(t, spec, operation); !reflect.DeepEqual(got, mine) {
			t.Fatalf("%s: contract %v, library %v", operation, got, mine)
		}
	}
	errorsSchema := obj(spec, "components", "schemas", "ValidationProblem", "properties", "errors")["additionalProperties"]
	if !reflect.DeepEqual(errorsSchema, map[string]any{"type": "array", "items": map[string]any{"type": "string"}}) {
		t.Fatal(errorsSchema)
	}
}
