package vpc

import "github.com/IBM/go-sdk-core/v5/core"

// nextPageStart extracts the `start` pagination token from a paginated List
// response's Next.Href. The VPC List* options take the token value, not the
// full href URL — passing the raw href fails with
// "The start parameter is invalid, item no longer found" once a list spans
// more than one page. Returns nil when the href carries no start param.
func nextPageStart(nextHref *string) *string {
	start, err := core.GetQueryParam(nextHref, "start")
	if err != nil {
		return nil
	}
	return start
}
