package notification

import "fmt"

type message struct {
	subject string
	body    string
}

func depositMessage(amount int64, currency string) message {
	m := money(amount, currency)
	return message{"You added " + m, "You added " + m + " to your wallet."}
}

func sentMessage(amount int64, currency string) message {
	m := money(amount, currency)
	return message{"You sent " + m, "Your transfer of " + m + " is complete."}
}

func receivedMessage(amount int64, currency string) message {
	m := money(amount, currency)
	return message{"You received " + m, m + " has arrived in your wallet."}
}

func money(amount int64, currency string) string {
	if currency == "USD" {
		return fmt.Sprintf("$%d.%02d", amount/100, amount%100)
	}
	return fmt.Sprintf("%d.%02d %s", amount/100, amount%100, currency)
}
