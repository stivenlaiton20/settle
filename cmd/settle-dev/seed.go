package main

import (
	"context"
	"fmt"

	"github.com/stivenlaiton20/settle/internal/ledger"
	"github.com/stivenlaiton20/settle/internal/money"
)

// seed loads a small marketplace: buyers pay in through a card processor,
// each order is settled between the seller, the courier and the platform
// fee, one order is refunded, and one seller is paid out to their bank.
//
// It runs only against an empty ledger, and every posting carries a fixed
// idempotency key, so being interrupted halfway and run again finishes the
// job instead of duplicating it.
func seed(ctx context.Context, svc *ledger.Service) error {
	existing, err := svc.Accounts(ctx, [16]byte{}, 1)
	if err != nil {
		return err
	}
	if len(existing.Items) > 0 {
		return nil
	}

	open := func(name string, kind ledger.AccountKind) (ledger.Account, error) {
		return svc.OpenAccount(ctx, name, kind, money.USD)
	}
	processor, err := open("Card processor", ledger.KindSystem)
	if err != nil {
		return err
	}
	fees, err := open("Platform fees", ledger.KindSystem)
	if err != nil {
		return err
	}
	payouts, err := open("Bank payouts", ledger.KindSystem)
	if err != nil {
		return err
	}
	lumen, err := open("Seller: Casa Lumen", ledger.KindCustomer)
	if err != nil {
		return err
	}
	arcilla, err := open("Seller: Taller Arcilla", ledger.KindCustomer)
	if err != nil {
		return err
	}
	courier, err := open("Courier: Ruta Norte", ledger.KindCustomer)
	if err != nil {
		return err
	}
	laura, err := open("Buyer: Laura M.", ledger.KindCustomer)
	if err != nil {
		return err
	}
	diego, err := open("Buyer: Diego R.", ledger.KindCustomer)
	if err != nil {
		return err
	}

	usd := func(minor int64) money.Money {
		amount, _ := money.New(minor, money.USD)
		return amount
	}
	transfer := func(key string, from, to ledger.Account, minor int64, reference string) (ledger.Result, error) {
		return svc.Transfer(ctx, ledger.TransferCommand{
			IdempotencyKey: "seed:" + key,
			Source:         from.ID,
			Destination:    to.ID,
			Amount:         usd(minor),
			Reference:      reference,
		})
	}
	// An order is split 88% to the seller, 7% to the courier and 5% to the
	// platform.
	settle := func(order string, buyer, seller ledger.Account, minor int64) (ledger.Result, error) {
		return svc.Settle(ctx, ledger.SettleCommand{
			IdempotencyKey: "seed:" + order + ":settle",
			Source:         buyer.ID,
			Amount:         usd(minor),
			Splits: []ledger.Split{
				{AccountID: seller.ID, Weight: 88},
				{AccountID: courier.ID, Weight: 7},
				{AccountID: fees.ID, Weight: 5},
			},
			Reference: order,
		})
	}

	if _, err := transfer("laura:topup", processor, laura, 250_00, "card ending 4242"); err != nil {
		return err
	}
	if _, err := transfer("diego:topup", processor, diego, 120_00, "card ending 1881"); err != nil {
		return err
	}
	if _, err := settle("order-1001", laura, lumen, 84_99); err != nil {
		return err
	}
	if _, err := settle("order-1002", diego, arcilla, 39_50); err != nil {
		return err
	}
	refunded, err := settle("order-1003", laura, arcilla, 61_25)
	if err != nil {
		return err
	}
	if _, err := settle("order-1004", diego, lumen, 72_10); err != nil {
		return err
	}
	_, err = svc.Reverse(ctx, ledger.ReverseCommand{
		IdempotencyKey: "seed:order-1003:refund",
		TransferID:     refunded.Transfer.ID,
	})
	if err != nil {
		return err
	}
	if _, err := transfer("lumen:payout-1", lumen, payouts, 100_00, "weekly payout"); err != nil {
		return err
	}

	fmt.Println("Loaded sample data: 8 accounts, 8 transfers.")
	return nil
}
