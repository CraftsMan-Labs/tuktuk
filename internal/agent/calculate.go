package agent

import (
	"errors"
	"math/big"
	"strings"
)

var (
	errExpression = errors.New("calculate expects an integer expression")
	errOverflow   = errors.New("calculate integer overflow")
	errZero       = errors.New("calculate division by zero")
)

// All recursive calls consume syntax first; Parse bounds that syntax to 512 bytes.
type expression struct{ rest string }

func calculate(input string) (string, error) {
	p := expression{rest: input}
	value, err := p.binary(1)
	if err != nil {
		return "", err
	}
	p.peek()
	if p.rest != "" {
		return "", errExpression
	}
	return value.String(), nil
}

func (p *expression) peek() byte {
	p.rest = strings.TrimLeft(p.rest, " \t\r\n")
	if p.rest == "" {
		return 0
	}
	return p.rest[0]
}

func precedence(op byte) int {
	switch op {
	case '+', '-':
		return 1
	case '*', '/', '%':
		return 2
	default:
		return 0
	}
}

func (p *expression) binary(min int) (*big.Int, error) {
	left, err := p.atom()
	if err != nil {
		return nil, err
	}
	for {
		op := p.peek()
		rank := precedence(op)
		if rank < min {
			return left, nil
		}
		p.rest = p.rest[1:]
		right, err := p.binary(rank + 1)
		if err != nil {
			return nil, err
		}
		if (op == '/' || op == '%') && right.Sign() == 0 {
			return nil, errZero
		}
		switch op {
		case '+':
			left.Add(left, right)
		case '-':
			left.Sub(left, right)
		case '*':
			left.Mul(left, right)
		case '/':
			left.Quo(left, right)
		case '%':
			left.Rem(left, right)
		}
		if !left.IsInt64() {
			return nil, errOverflow
		}
	}
}

func (p *expression) atom() (*big.Int, error) {
	op := p.peek()
	if op == '(' {
		p.rest = p.rest[1:]
		value, err := p.binary(1)
		if err != nil {
			return nil, err
		}
		if p.peek() != ')' {
			return nil, errExpression
		}
		p.rest = p.rest[1:]
		return value, nil
	}
	if op == '+' || op == '-' {
		p.rest = p.rest[1:]
		p.peek()
	}
	n := 0
	for n < len(p.rest) && p.rest[n] >= '0' && p.rest[n] <= '9' {
		n++
	}
	if n == 0 {
		if op != '+' && op != '-' {
			return nil, errExpression
		}
		value, err := p.atom()
		if err != nil {
			return nil, err
		}
		return signed(value, op)
	}
	// Trim leading zeros before checking the number of significant digits.
	digits := strings.TrimLeft(p.rest[:n], "0")
	p.rest = p.rest[n:]
	if len(digits) > 19 {
		return nil, errOverflow
	}
	value := new(big.Int)
	if digits != "" {
		value.SetString(digits, 10)
	}
	return signed(value, op)
}

func signed(value *big.Int, op byte) (*big.Int, error) {
	if op == '-' {
		value.Neg(value)
	}
	if !value.IsInt64() {
		return nil, errOverflow
	}
	return value, nil
}
