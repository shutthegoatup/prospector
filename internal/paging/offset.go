package paging

// Offset is how many rows a page whose cursor counts them starts after: 0 at the start.
func (p Page) Offset() (int, error) {
	at, err := p.At(1)
	if err != nil {
		return 0, err
	}
	return int(at[0]), nil
}

// NextOffset is the cursor for the page after one that started at from, of total rows;
// "" when that page was the last.
func (p Page) NextOffset(from int, total int64) string {
	if end := from + p.Size(); int64(end) < total {
		return Cursor(int64(end))
	}
	return ""
}
