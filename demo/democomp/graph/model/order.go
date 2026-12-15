package model

type Order struct {
	ID              string  `json:"id"`
	OriginID        string  `json:"originId"`
	CustomerID      string  `json:"-"`
	ProductID       *string `json:"-"`
	ProductOriginID string  `json:"productOriginId"`
	Deleted         bool    `json:"deleted"`
}
