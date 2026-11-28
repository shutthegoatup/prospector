package paging

import "gorm.io/gorm"

// ByID reads a page of what q matches in id order, newest first when newest, from the
// row after the one the cursor names, and the cursor for the page after; "" when this
// page is the last. Rows arriving or changing while the list is walked move no other
// between pages.
func ByID[T any](q *gorm.DB, page Page, newest bool, id func(T) int64) ([]T, string, error) {
	at, err := page.At(1)
	if err != nil {
		return nil, "", err
	}
	rows := []T{}
	switch {
	case newest && at[0] == NoneBefore:
		return rows, "", nil
	case newest && at[0] > 0:
		q = q.Where("id < ?", at[0])
	case !newest && at[0] > 0:
		q = q.Where("id > ?", at[0])
	}
	order := "id"
	if newest {
		order = "id desc"
	}
	if err := q.Order(order).Limit(page.Size() + 1).Find(&rows).Error; err != nil {
		return nil, "", err
	}
	if len(rows) <= page.Size() {
		return rows, "", nil
	}
	rows = rows[:page.Size()]
	return rows, Cursor(id(rows[len(rows)-1])), nil
}
