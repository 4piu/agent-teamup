package webserver

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
)

// Port decodes the JSON Schema integer range for the saved Web UI port.
type Port int

func (port *Port) UnmarshalJSON(data []byte) error {
	var number any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&number); err != nil {
		return err
	}
	if number, ok := number.(json.Number); ok {
		value, ok := new(big.Rat).SetString(number.String())
		if ok && value.IsInt() && value.Sign() >= 0 && value.Num().IsInt64() && value.Num().Int64() <= 65535 {
			*port = Port(value.Num().Int64())
			return nil
		}
	}
	return errors.New("port must be an integer from 0 to 65535")
}
