package sales

import (
	"fmt"
	"math/big"
	"strings"
)

func PurchaseMainQuantity(quantity int64, sourceFactor, targetFactor string) (*big.Rat, error) {
	parse := func(text string) *big.Rat {
		text = strings.TrimSpace(text)
		whole, fraction, dot := strings.Cut(text, ".")
		if len(text) > 80 || whole == "" || dot && fraction == "" {
			return nil
		}
		for _, digit := range whole + fraction {
			if digit < '0' || digit > '9' {
				return nil
			}
		}
		value, ok := new(big.Rat).SetString(text)
		if !ok || value.Sign() <= 0 {
			return nil
		}
		return value
	}
	source, target := parse(sourceFactor), parse(targetFactor)
	if quantity <= 0 || source == nil || target == nil {
		return nil, fmt.Errorf("数量或采购主单位倍率无效")
	}
	return new(big.Rat).Mul(new(big.Rat).SetInt64(quantity), new(big.Rat).Quo(source, target)), nil
}
