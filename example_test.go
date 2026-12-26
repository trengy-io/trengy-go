package trengy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/trengy-io/trengy-go"
)

// Get the current price. No key is needed.
func Example() {
	client, err := trengy.New()
	if err != nil {
		log.Fatal(err)
	}
	info, err := client.GetEnergyInfo(context.Background(), nil)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(info.IsSystemActive, info.EnergyUnitPriceInSun, info.MinEnergyOrderAmount)
}

// Buy Energy and wait for delivery. Save the request before it is sent.
func ExampleClient_BuyAndWait() {
	ctx := context.Background()
	client, err := trengy.New(trengy.WithAPIKey(os.Getenv("TRENGY_API_KEY")))
	if err != nil {
		log.Fatal(err)
	}
	account, err := client.GetAccountInfo(ctx)
	if err != nil {
		log.Fatal(err)
	}
	request := trengy.CreateOrderRequest{
		ReceiveAddress: "<recipient address>",        // TRON address that gets the Energy
		ResourceValue:  65000,                        // Energy units
		ClientOrderID:  "order-2026-001",             // your own unique order number
		ExpectedPrice:  account.EnergyUnitPriceInSun, // refuse if the price changed
	}
	// Save the request now, before it is sent.

	result, err := client.BuyAndWait(ctx, request, nil)
	var timeout *trengy.WaitTimeoutError
	var checkFailed *trengy.OrderCheckFailedError
	var outcomeUnknown *trengy.PurchaseOutcomeUnknownError
	switch {
	case err == nil:
		// ResourcesDelegated: delivered. Refunded: not delivered, the money is back on the balance.
		fmt.Println("Final status:", result.Status())
	case errors.As(err, &timeout):
		// Accepted and paid. Do not buy again: check it later with GetOrder(timeout.OrderID).
		fmt.Println("Accepted, check later:", timeout.OrderID)
	case errors.As(err, &checkFailed):
		fmt.Println("Accepted, check later:", checkFailed.OrderID)
	case errors.As(err, &outcomeUnknown):
		// Maybe paid. Send the same request again, with the same ClientOrderID.
		fmt.Println("Outcome unknown, repeat the same request:", outcomeUnknown.ClientOrderID)
	default:
		// A refusal or a wrong argument: this call charged nothing.
		log.Fatal(err)
	}
}

// Keep the request and the order state outside the process (a file here, your database in production).
// Run it again after any crash: it never buys twice.
func ExampleClient_CreateOrder() {
	ctx := context.Background()
	client, err := trengy.New(trengy.WithAPIKey(os.Getenv("TRENGY_API_KEY")))
	if err != nil {
		log.Fatal(err)
	}

	type saved struct {
		Request trengy.CreateOrderRequest
		State   string
		OrderID int64
	}
	const file = "order-2026-001.json"
	var state saved
	if raw, err := os.ReadFile(file); err == nil {
		if err := json.Unmarshal(raw, &state); err != nil {
			log.Fatal(err)
		}
	}
	if state.Request.ClientOrderID == "" {
		account, err := client.GetAccountInfo(ctx)
		if err != nil {
			log.Fatal(err)
		}
		state.Request = trengy.CreateOrderRequest{
			ReceiveAddress: "<recipient address>",        // TRON address that gets the Energy
			ResourceValue:  65000,                        // Energy units
			ClientOrderID:  "order-2026-001",             // your own unique order number: required
			ExpectedPrice:  account.EnergyUnitPriceInSun, // refuse if the price changed
		}
	}
	save := func(s string, id int64) {
		state.State, state.OrderID = s, id
		raw, _ := json.Marshal(state)
		if err := os.WriteFile(file, raw, 0o600); err != nil {
			log.Fatal(err)
		}
	}

	if state.State != "accepted" {
		previous := state.State
		// Before every send: from here on it may be charged. Any error but *trengy.APIError leaves "unknown":
		// run again later, the same request never charges twice.
		save("unknown", 0)
		accepted, err := client.CreateOrder(ctx, state.Request)
		var refusal *trengy.APIError
		switch {
		case err == nil:
			save("accepted", accepted.ID)
		case errors.As(err, &refusal):
			// A proven refusal of this call. After an earlier unknown outcome it proves nothing.
			if previous != "unknown" {
				save("refused", 0)
			}
			log.Fatal(err)
		default:
			log.Fatal(err)
		}
	}

	// Accepted: never buy again, check the order by its number (WaitForOrder waits for the final status).
	order, err := client.GetOrder(ctx, state.OrderID)
	if err != nil {
		log.Fatal(err)
	}
	if order.ID != state.OrderID {
		log.Fatalf("asked for order %d, the answer is for %d", state.OrderID, order.ID)
	}
	fmt.Println("Order", order.ID, order.Status)
}
