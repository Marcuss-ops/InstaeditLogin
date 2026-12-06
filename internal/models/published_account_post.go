package models

import "time"

// PublishedAccountPost is the latest successful publication known to
// InstaEdit for one connected platform account.
type PublishedAccountPost struct {
	PublishedAt *time.Time
	Title       string
	VideoID     string
}
