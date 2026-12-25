package orm

import (
	"fmt"
	"net/url"
	"reflect"
	"strconv"
	"time"
)

// PageLinks contains navigable URLs. Missing destinations are omitted from JSON.
type PageLinks struct {
	First string `json:"first,omitempty"`
	Prev  string `json:"prev,omitempty"`
	Next  string `json:"next,omitempty"`
	Last  string `json:"last,omitempty"`
}

// pageURL changes only the pagination parameter, including on the first page.
// A missing cursor means the unbounded start, so omit it from the URL.
func pageURL(base *url.URL, key, value string) string {
	if base == nil {
		return ""
	}
	u := *base
	query := u.Query()
	if value == "" {
		query.Del(key)
	} else {
		query.Set(key, value)
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func pageParam(fallback string, param []string) string {
	if len(param) != 0 && param[0] != "" {
		return param[0]
	}
	return fallback
}

func numberedLinks(base *url.URL, key string, page int, prev, next bool) PageLinks {
	links := PageLinks{First: pageURL(base, key, "1")}
	if prev {
		links.Prev = pageURL(base, key, strconv.Itoa(page-1))
	}
	if next {
		links.Next = pageURL(base, key, strconv.FormatUint(uint64(page)+1, 10))
	}
	return links
}

// Links returns first, previous, next and last URLs preserving the request's
// other query parameters. The optional parameter name defaults to "page".
func (p Page[T]) Links(base *url.URL, param ...string) PageLinks {
	key := pageParam("page", param)
	links := numberedLinks(base, key, p.Page, p.HasPrev, p.HasNext)
	if p.TotalPages > 0 {
		links.Last = pageURL(base, key, strconv.Itoa(p.TotalPages))
	}
	return links
}

// Links returns first, previous and next URLs using "page" or a custom name.
func (p SimplePage[T]) Links(base *url.URL, param ...string) PageLinks {
	return numberedLinks(base, pageParam("page", param), p.Page, p.HasPrev, p.HasNext)
}

// Links returns first and next URLs using "cursor" or a custom name.
// Scalar cursors are formatted as text, with time.Time in RFC3339Nano.
func (p CursorPage[T]) Links(base *url.URL, param ...string) PageLinks {
	key := pageParam("cursor", param)
	links := PageLinks{First: pageURL(base, key, "")}
	if p.HasMore && p.NextCursor != nil {
		v := reflect.Indirect(reflect.ValueOf(p.NextCursor))
		if v.IsValid() {
			value := fmt.Sprint(v.Interface())
			if t, ok := v.Interface().(time.Time); ok {
				value = t.Format(time.RFC3339Nano)
			}
			links.Next = pageURL(base, key, value)
		}
	}
	return links
}

// Links returns first, previous and next URLs using "cursor" or a custom name.
func (p KeysetPage[T]) Links(base *url.URL, param ...string) PageLinks {
	key := pageParam("cursor", param)
	links := PageLinks{First: pageURL(base, key, "")}
	if p.PrevCursor != "" {
		links.Prev = pageURL(base, key, p.PrevCursor)
	}
	if p.NextCursor != "" {
		links.Next = pageURL(base, key, p.NextCursor)
	}
	return links
}
