package app

// Pages of the lists below.
const (
	MaxPage = 100
)

// page checks and bounds the size of a page.
func page(limit, byDefault int) (int, error) {
	if limit < 0 {
		return 0, bad("limit", "must not be negative")
	}
	return size(limit, byDefault, MaxPage), nil
}
