package domain

const DefaultPaginationSize = 20

type ApiCode uint8

const (
	ApiCodeSuccess ApiCode = iota
	ApiCodeInput   ApiCode = 1
	// ApiCodeResourceUnavailable means the request needs a resource the server does not serve or is not
	// configured with, ex: a model without provider, or the media library.
	ApiCodeResourceUnavailable ApiCode = 2
	ApiCodeSystem              ApiCode = 99
)

type ApiResponse[T any] struct {
	Code    ApiCode `json:"code"`
	Message string  `json:"message,omitzero"`
	Data    T       `json:"data,omitzero"`
}

type EmptyPayload struct{}

func (c ApiCode) WithError(err error) ApiResponse[EmptyPayload] {
	return ApiResponse[EmptyPayload]{
		Code:    c,
		Message: err.Error(),
	}
}

func (c ApiCode) WithData[T any](data T) ApiResponse[T] {
	return ApiResponse[T]{
		Code: c,
		Data: data,
	}
}

func (c ApiCode) WithMessage(message string) ApiResponse[EmptyPayload] {
	return ApiResponse[EmptyPayload]{
		Code:    c,
		Message: message,
	}
}

func (c ApiCode) Empty() ApiResponse[EmptyPayload] {
	return ApiResponse[EmptyPayload]{
		Code: c,
	}
}
