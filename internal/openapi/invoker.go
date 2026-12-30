package openapi

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/baidubce/bce-cli/internal/config"
	"github.com/baidubce/bce-cli/internal/i18n"
	"github.com/baidubce/bce-cli/internal/meta"
	"github.com/baidubce/bce-sdk-go/auth"
	"github.com/baidubce/bce-sdk-go/bce"
)

// Invoker executes a single BCE API call.
type Invoker struct {
	profile   *config.Profile
	api       *meta.Api
	params    map[string]string
	scheme    string // "http" or "https"
	endpoint  string // hostname only, e.g. "bcc.bj.baidubce.com"
	overrides *config.FlagOverrides
	timeout   int // request timeout in seconds; 0 means default (15s)
}

// NewInvoker resolves the endpoint from overrides > profile > API subcategory > product metadata.
func NewInvoker(
	profile *config.Profile,
	api *meta.Api,
	params map[string]string,
	overrides *config.FlagOverrides,
	product *meta.Product,
) (*Invoker, error) {
	subCategoryName := ""
	if overrides.Endpoint == "" && profile.Endpoint == "" && len(product.ProductSubCategoryEndpoints) > 0 {
		vf, err := meta.LoadVersionFile(i18n.GetLanguage(), product.Code)
		if err != nil {
			return nil, fmt.Errorf("resolve endpoint for service %q API %q: %w", product.Code, api.Name, err)
		}
		subCategoryName = vf.Apis[api.Name].ProductSubCategoryName
	}
	endpoint, err := resolveEndpoint(profile, overrides, product, subCategoryName)
	if err != nil {
		return nil, err
	}
	scheme, err := resolveScheme(product, overrides.Scheme)
	if err != nil {
		return nil, err
	}
	return &Invoker{
		profile:   profile,
		api:       api,
		params:    params,
		scheme:    scheme,
		endpoint:  endpoint,
		overrides: overrides,
		timeout:   overrides.Timeout,
	}, nil
}

// resolveScheme determines the protocol to use.
// If the user specified --scheme, validate it against the protocols listed in
// product.Protocol (pipe-separated, e.g. "HTTP|HTTPS"). Returns an error when
// the requested scheme is not supported by the product.
// When no override is given, the first protocol in the list is used; defaults to "https".
func resolveScheme(product *meta.Product, override string) (string, error) {
	// Parse supported schemes from product metadata.
	supported := parseSupportedSchemes(product.Protocol)

	if override != "" {
		lower := strings.ToLower(override)
		if lower != "http" && lower != "https" {
			return "", fmt.Errorf("invalid --scheme %q: must be http or https", override)
		}
		if len(supported) > 0 && !containsScheme(supported, lower) {
			return "", fmt.Errorf(
				"scheme %q is not supported for service %q (supported: %s)",
				lower, product.Code, strings.Join(supported, ", "),
			)
		}
		return lower, nil
	}

	// Default: prefer https; fall back to first listed protocol if https is not supported.
	if len(supported) == 0 || containsScheme(supported, "https") {
		return "https", nil
	}
	return supported[0], nil
}

// parseSupportedSchemes splits a protocol string like "HTTP|HTTPS" into
// lowercase scheme names ["http", "https"].
func parseSupportedSchemes(protocol string) []string {
	if protocol == "" {
		return nil
	}
	parts := strings.Split(protocol, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.ToLower(strings.TrimSpace(p)))
	}
	return out
}

func containsScheme(schemes []string, s string) bool {
	for _, v := range schemes {
		if v == s {
			return true
		}
	}
	return false
}

// endpointWithScheme prefixes the resolved scheme explicitly. The BCE SDK
// treats endpoints without a "://" prefix as http, so relying on its default
// would silently downgrade https requests.
func endpointWithScheme(scheme, endpoint string) string {
	return scheme + "://" + endpoint
}

func resolveEndpoint(p *config.Profile, ov *config.FlagOverrides, product *meta.Product, subCategoryName string) (string, error) {
	if ov.Endpoint != "" {
		return ov.Endpoint, nil
	}
	if p.Endpoint != "" {
		return p.Endpoint, nil
	}
	region := ov.Region
	if region == "" {
		region = p.Region
	}

	endpoints := product.Endpoint
	target := fmt.Sprintf("service %q", product.Code)
	if subCategoryName != "" {
		for _, subCategory := range product.ProductSubCategoryEndpoints {
			if subCategory.Name == subCategoryName {
				endpoints = subCategory.Endpoint
				target += fmt.Sprintf(" subcategory %q", subCategoryName)
				break
			}
		}
	}

	if region == "" {
		return "", fmt.Errorf("region is required for %s (supported: %s): use --region, set BCE_REGION, or set it in your profile (e.g. bce configure set --region bj)",
			target, supportedRegions(endpoints))
	}
	if ep := endpoints[region]; ep != "" {
		return ep, nil
	}
	return "", fmt.Errorf("region %q is not supported or has no endpoint for %s (supported: %s)", region, target, supportedRegions(endpoints))
}

// supportedRegions lists only regions with nonempty endpoints in the selected mapping.
func supportedRegions(endpoints map[string]string) string {
	regions := make([]string, 0, len(endpoints))
	for region, endpoint := range endpoints {
		if region != "" && endpoint != "" {
			regions = append(regions, region)
		}
	}
	sort.Strings(regions)
	if len(regions) == 0 {
		return "none"
	}
	return strings.Join(regions, ", ")
}

// rawResponse distinguishes non-JSON bodies from decoded JSON strings.
type rawResponse []byte

// Call returns decoded JSON or the original bytes for a non-JSON response.
func (inv *Invoker) Call() (any, error) {
	// Apply parameter defaults for values not provided by the user.
	params := make(map[string]string, len(inv.params))
	for k, v := range inv.params {
		params[k] = v
	}
	for _, p := range inv.api.Parameters {
		if _, ok := params[p.Name]; !ok && p.Default != nil {
			params[p.Name] = defaultToString(p.Default)
		}
	}

	// Build URI: replace {version} and {paramName} path variables
	uri := buildURI(inv.api.URI, inv.api.Parameters, params)

	// Split any fixed query params embedded in the URI template (e.g. "?authorizeRule")
	// so they are passed via SetParam rather than left in the path where the SDK would
	// percent-encode the '?' into '%3F'.
	fixedQueryParams := make(map[string]string)
	if idx := strings.IndexByte(uri, '?'); idx >= 0 {
		for _, part := range strings.Split(uri[idx+1:], "&") {
			if k, v, ok := strings.Cut(part, "="); ok {
				fixedQueryParams[k] = v
			} else if part != "" {
				fixedQueryParams[part] = ""
			}
		}
		uri = uri[:idx]
	}

	// Distribute params by position (needed for both dry-run and real request)
	queryParams := make(map[string]string)
	for k, v := range fixedQueryParams {
		queryParams[k] = v
	}
	headerParams := make(map[string]string)
	bodyParams := make(map[string]interface{})
	for _, p := range inv.api.Parameters {
		val, ok := params[p.Name]
		if !ok {
			continue
		}
		switch strings.ToUpper(p.Position) {
		case "QUERY":
			queryParams[p.Name] = val
		case "HEADER":
			headerParams[p.Name] = val
		case "BODY":
			bodyParams[p.Name] = coerceValue(p, val)
		case "URL":
			// already substituted in buildURI
		}
	}

	if inv.overrides.DryRun {
		fmt.Fprintf(os.Stderr, "[DRY-RUN] %s %s://%s%s\n", inv.api.Method, inv.scheme, inv.endpoint, uri)
		if len(queryParams) > 0 {
			fmt.Fprintf(os.Stderr, "[DRY-RUN] Query: %s\n", formatQueryParams(queryParams))
		}
		for k, v := range headerParams {
			fmt.Fprintf(os.Stderr, "[DRY-RUN] Header: %s: %s\n", k, redactHeaderValue(k, v))
		}
		if len(bodyParams) > 0 {
			raw, _ := json.MarshalIndent(bodyParams, "", "  ")
			fmt.Fprintf(os.Stderr, "[DRY-RUN] Body:\n%s\n", raw)
		}
		return nil, nil
	}

	creds, err := inv.profile.Credentials()
	if err != nil {
		return nil, err
	}

	// The BCE SDK defaults to http for endpoints without an explicit scheme
	// (bce-sdk-go http.Request.SetEndpoint falls back to "http" and bce
	// DEFAULT_PROTOCOL is "http"), so always prefix the scheme explicitly;
	// otherwise an https request silently degrades to http on the wire.
	sdkEndpoint := endpointWithScheme(inv.scheme, inv.endpoint)

	timeoutMs := inv.timeout * 1000
	if timeoutMs <= 0 {
		timeoutMs = 15 * 1000
	}

	conf := &bce.BceClientConfiguration{
		Endpoint:    sdkEndpoint,
		Credentials: creds,
		SignOption: &auth.SignOptions{
			HeadersToSign: auth.DEFAULT_HEADERS_TO_SIGN,
			ExpireSeconds: auth.DEFAULT_EXPIRE_SECONDS,
		},
		Retry:                     bce.DEFAULT_RETRY_POLICY,
		ConnectionTimeoutInMillis: timeoutMs,
	}
	client := bce.NewBceClient(conf, &auth.BceV1Signer{})

	req := &bce.BceRequest{}
	req.SetMethod(inv.api.Method)
	req.SetUri(uri)

	for k, v := range queryParams {
		req.SetParam(k, v)
	}
	for k, v := range headerParams {
		req.SetHeader(k, v)
	}

	if len(bodyParams) > 0 {
		bodyBytes, err := json.Marshal(bodyParams)
		if err != nil {
			return nil, fmt.Errorf("marshal request body: %w", err)
		}
		body, err := bce.NewBodyFromBytes(bodyBytes)
		if err != nil {
			return nil, fmt.Errorf("create request body: %w", err)
		}
		req.SetBody(body)
		req.SetHeader("Content-Type", "application/json;charset=utf-8")
	}

	if inv.overrides.Debug {
		fmt.Fprintf(os.Stderr, "[DEBUG] > %s %s://%s%s\n", req.Method(), inv.scheme, inv.endpoint, req.Uri())
		if len(queryParams) > 0 {
			fmt.Fprintf(os.Stderr, "[DEBUG] > Query: %s\n", formatQueryParams(queryParams))
		}
		for k, v := range headerParams {
			fmt.Fprintf(os.Stderr, "[DEBUG] > Header: %s: %s\n", k, redactHeaderValue(k, v))
		}
		if len(bodyParams) > 0 {
			fmt.Fprintf(os.Stderr, "[DEBUG] > Header: Content-Type: application/json;charset=utf-8\n")
			raw, _ := json.MarshalIndent(bodyParams, "", "  ")
			fmt.Fprintf(os.Stderr, "[DEBUG] > Body:\n%s\n", raw)
		}
	}

	resp := &bce.BceResponse{}
	if err := client.SendRequest(req, resp); err != nil {
		return nil, formatError(err)
	}
	defer resp.Body().Close()

	if inv.overrides.Debug {
		fmt.Fprintf(os.Stderr, "[DEBUG] < Status: %d\n", resp.StatusCode())
		for k, v := range resp.Headers() {
			fmt.Fprintf(os.Stderr, "[DEBUG] < Header: %s: %s\n", k, redactHeaderValue(k, v))
		}
	}

	if resp.IsFail() {
		svcErr := resp.ServiceError()
		if svcErr != nil {
			return nil, fmt.Errorf("[%s] %s (requestId: %s)", svcErr.Code, svcErr.Message, svcErr.RequestId)
		}
		return nil, fmt.Errorf("request failed with status %d", resp.StatusCode())
	}

	// 204 No Content and similar empty responses have no JSON body.
	if resp.StatusCode() == 204 {
		return nil, nil
	}

	body, err := io.ReadAll(resp.Body())
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if inv.overrides.Debug {
		fmt.Fprintf(os.Stderr, "[DEBUG] < Body:\n%s\n", body)
	}
	return decodeResponse(body), nil
}

func decodeResponse(body []byte) any {
	if len(body) == 0 {
		return nil
	}
	var result any
	if err := json.Unmarshal(body, &result); err != nil {
		return rawResponse(body)
	}
	return result
}

// buildURI replaces URL-position parameter placeholders in the URI template.
func buildURI(uriTemplate string, params []meta.Parameter, values map[string]string) string {
	uri := uriTemplate
	for _, p := range params {
		if strings.ToUpper(p.Position) == "URL" {
			if val, ok := values[p.Name]; ok {
				uri = strings.ReplaceAll(uri, "{"+p.Name+"}", val)
			}
		}
	}
	return uri
}

// coerceValue converts a string flag value to the appropriate Go type based on parameter type.
func coerceValue(p meta.Parameter, val string) interface{} {
	switch strings.ToLower(p.Type) {
	case "integer", "int", "long":
		if n, err := strconv.ParseInt(val, 10, 64); err == nil {
			return n
		}
	case "double", "float", "float64":
		if f, err := strconv.ParseFloat(val, 64); err == nil {
			return f
		}
	case "boolean":
		return strings.ToLower(val) == "true"
	case "list", "object":
		var v interface{}
		if err := json.Unmarshal([]byte(val), &v); err == nil {
			return v
		}
	}
	return val
}

// defaultToString converts a schema default value (unmarshaled from JSON as any)
// to the string form used in the params map.
// JSON numbers decode as float64; booleans as bool; strings stay as-is.
func defaultToString(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case bool:
		if val {
			return "true"
		}
		return "false"
	case float64:
		if val == float64(int64(val)) {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'f', -1, 64)
	default:
		return fmt.Sprintf("%v", v)
	}
}

// sensitiveHeaders are never printed verbatim in --debug / --dry-run output:
// they carry bearer tokens or STS session tokens.
var sensitiveHeaders = map[string]bool{
	"authorization":        true,
	"x-bce-security-token": true,
	"x-bce-session-token":  true,
}

// sensitiveNameFragments mark query parameters whose values must not be printed.
var sensitiveNameFragments = []string{"token", "secret", "password", "signature", "credential"}

// redactHeaderValue masks the value of a credential-bearing header.
func redactHeaderValue(name, value string) string {
	if value == "" || !sensitiveHeaders[strings.ToLower(name)] {
		return value
	}
	return "[REDACTED]"
}

// formatQueryParams renders query parameters for diagnostic output, masking
// values whose parameter name suggests they carry credentials.
func formatQueryParams(params map[string]string) string {
	parts := make([]string, 0, len(params))
	for k, v := range params {
		if v != "" {
			lower := strings.ToLower(k)
			for _, frag := range sensitiveNameFragments {
				if strings.Contains(lower, frag) {
					v = "[REDACTED]"
					break
				}
			}
		}
		parts = append(parts, k+"="+v)
	}
	sort.Strings(parts)
	return strings.Join(parts, "&")
}

func formatError(err error) error {
	switch e := err.(type) {
	case *bce.BceServiceError:
		return fmt.Errorf("[%s] %s (requestId: %s)", e.Code, e.Message, e.RequestId)
	case *bce.BceClientError:
		return fmt.Errorf("client error: %s", e.Error())
	}
	return err
}
