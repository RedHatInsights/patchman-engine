package middlewares

import (
	"app/base/utils"
	"context"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/pkg/errors"
	"github.com/redhatinsights/platform-go-middlewares/v2/identity"
	"golang.org/x/sync/singleflight"
	"google.golang.org/grpc"

	"github.com/project-kessel/kessel-sdk-go/kessel/auth"
	kesselv2 "github.com/project-kessel/kessel-sdk-go/kessel/inventory/v1beta2"
	kesselRbacV2 "github.com/project-kessel/kessel-sdk-go/kessel/rbac/v2"
)

const (
	oidcTimeout         = 10 * time.Second
	discoveryRetryDelay = 5 * time.Second
	discoveryFlightKey  = "oidc-discovery"
)

var (
	// guards credentials and the last discovery failure
	credentialsMu     sync.Mutex
	credentials       *auth.OAuth2ClientCredentials
	discoveryErr      error
	discoveryFailedAt time.Time
	discoveryGroup    singleflight.Group
	// bounds OIDC discovery and token calls
	oidcHTTPClient = &http.Client{Timeout: oidcTimeout}
)

// getCredentials lazily builds the single OAuth2 client shared by Kessel gRPC and authenticated RBAC calls.
// Concurrent callers share one discovery attempt and its error, and a failed attempt is not retried for
// discoveryRetryDelay, so an unreachable OIDC server cannot pile up requests. Each caller stops waiting
// when its own ctx is done.
func getCredentials(ctx context.Context) (*auth.OAuth2ClientCredentials, error) {
	cfg := &utils.CoreCfg
	if cfg.KesselAuthOIDCIssuer == "" || cfg.KesselAuthClientID == "" || cfg.KesselAuthClientSecret == "" {
		return nil, errors.New(
			"KESSEL_AUTH_OIDC_ISSUER, KESSEL_AUTH_CLIENT_ID and KESSEL_AUTH_CLIENT_SECRET must be set")
	}
	credentialsMu.Lock()
	creds, lastErr, failedAt := credentials, discoveryErr, discoveryFailedAt
	credentialsMu.Unlock()
	if creds != nil {
		return creds, nil
	}
	if lastErr != nil && time.Since(failedAt) < discoveryRetryDelay {
		return nil, lastErr
	}

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case res := <-discoveryGroup.DoChan(discoveryFlightKey, discoverCredentials):
		if res.Err != nil {
			return nil, res.Err
		}
		return res.Val.(*auth.OAuth2ClientCredentials), nil
	}
}

// discoverCredentials runs detached from any request context because its result is shared between requests.
func discoverCredentials() (any, error) {
	cfg := &utils.CoreCfg
	ctx, cancel := context.WithTimeout(context.Background(), oidcTimeout)
	defer cancel()
	discovery, err := auth.FetchOIDCDiscovery(
		ctx, cfg.KesselAuthOIDCIssuer, auth.FetchOIDCDiscoveryOptions{HttpClient: oidcHTTPClient})

	credentialsMu.Lock()
	defer credentialsMu.Unlock()
	if err != nil {
		discoveryErr, discoveryFailedAt = errors.Wrap(err, "OIDC discovery failed"), time.Now()
		return nil, discoveryErr
	}
	creds := auth.NewOAuth2ClientCredentials(cfg.KesselAuthClientID, cfg.KesselAuthClientSecret, discovery.TokenEndpoint)
	credentials, discoveryErr = &creds, nil
	return credentials, nil
}

// fetchToken returns a non-empty SSO service-account access token; the SDK caches and refreshes it.
func fetchToken(ctx context.Context, creds *auth.OAuth2ClientCredentials) (string, error) {
	token, err := creds.GetToken(ctx, auth.GetTokenOptions{HttpClient: oidcHTTPClient})
	if err != nil {
		return "", errors.Wrap(err, "failed to get access token")
	}
	if token.AccessToken == "" {
		return "", errors.New("SSO returned an empty access token")
	}
	return token.AccessToken, nil
}

func getBearerToken(ctx context.Context) (string, error) {
	creds, err := getCredentials(ctx)
	if err != nil {
		return "", err
	}
	return fetchToken(ctx, creds)
}

func setupClient(ctx context.Context) (kesselv2.KesselInventoryServiceClient, *grpc.ClientConn, error) {
	clientBuilder := kesselv2.NewClientBuilder(utils.CoreCfg.KesselURL)
	if utils.CoreCfg.KesselInsecure { // insecure TLS, the SDK drops call credentials here
		clientBuilder = clientBuilder.Insecure()
	} else if utils.CoreCfg.KesselAuthEnabled {
		creds, err := getCredentials(ctx)
		if err != nil {
			return nil, nil, err
		}
		// The SDK refreshes gRPC tokens with http.DefaultClient (no timeout); warming the cache here keeps the
		// refresh inside oidcHTTPClient's bounds.
		if _, err = fetchToken(ctx, creds); err != nil {
			return nil, nil, err
		}
		clientBuilder = clientBuilder.OAuth2ClientAuthenticated(creds, nil)
	}
	return clientBuilder.Build()
}

func buildPermission(c *gin.Context) string {
	permission := "patch_system_"
	nameSplit := strings.Split(c.HandlerName(), ".")
	handlerName := nameSplit[len(nameSplit)-1]
	if strings.HasPrefix(handlerName, "Template") {
		permission = "patch_template_"
	}

	switch c.Request.Method {
	case http.MethodGet, http.MethodPost:
		permission += "view"
	case http.MethodPatch, http.MethodPut, http.MethodDelete:
		permission += "edit"
	}

	return permission
}

func useStreamedListObjects(
	c *gin.Context, client kesselv2.KesselInventoryServiceClient, xrhid *identity.XRHID, permission string,
) ([]*kesselv2.StreamedListObjectsResponse, error) {
	sloReqContext, sloContextCancel := context.WithCancel(c.Request.Context())
	defer sloContextCancel()

	workspaces := make([]*kesselv2.StreamedListObjectsResponse, 0)
	start := time.Now()
	var userID string
	switch {
	case xrhid.Identity.User != nil && xrhid.Identity.User.UserID != "":
		userID = xrhid.Identity.User.UserID
	case xrhid.Identity.ServiceAccount != nil && xrhid.Identity.ServiceAccount.UserId != "":
		userID = xrhid.Identity.ServiceAccount.UserId
	default:
		return nil, errors.New("user_id not found in identity")
	}
	for res, err := range kesselRbacV2.ListWorkspaces(
		sloReqContext, client, kesselRbacV2.PrincipalSubject(userID, "redhat"), permission, "",
	) {
		if err != nil {
			utils.LogError(
				"err", err, "durationMs", time.Since(start).Milliseconds(), "permission", permission,
				"received_count", len(workspaces), "failed to useStreamedListObjects",
			)
			return nil, err
		}
		workspaces = append(workspaces, res)
	}

	utils.LogDebug(
		"durationMs", time.Since(start).Milliseconds(), "permission", permission, "received_count", len(workspaces),
		"retrieved workspaces",
	)
	return workspaces, nil
}

func hasPermissionKessel(c *gin.Context) {
	client, conn, err := setupClient(c.Request.Context())
	if err != nil {
		utils.LogError("err", err, "failed to setup Kessel service client")
		c.AbortWithStatusJSON(http.StatusInternalServerError, utils.ErrorResponse{
			Error: "Unexpected server error", // missing cert or failed to make a new gRPC client
		})
		serviceErrorCnt.WithLabelValues("kessel", strconv.Itoa(http.StatusInternalServerError)).Inc()
		return
	}
	defer func() {
		if closeErr := conn.Close(); closeErr != nil {
			utils.LogError("err", closeErr, "failed to close gRPC client")
		}
	}()

	xrhid, err := utils.ParseXRHID(c.GetHeader("x-rh-identity"))
	if err != nil {
		utils.LogError("err", err, "failed to ParseXRHID")
		c.AbortWithStatusJSON(http.StatusUnauthorized, utils.ErrorResponse{Error: "Invalid x-rh-identity header"})
		return
	}

	workspaces, err := useStreamedListObjects(c, client, xrhid, buildPermission(c))
	if err != nil {
		// already logged in useStreamedListObjects
		c.AbortWithStatusJSON(http.StatusInternalServerError, utils.ErrorResponse{
			Error: "Communication with RBAC failed",
		})
		serviceErrorCnt.WithLabelValues("kessel", strconv.Itoa(http.StatusInternalServerError)).Inc()
		return
	}

	workspaceIDs := make([]string, 0, len(workspaces))
	for _, workspace := range workspaces {
		workspaceIDs = append(workspaceIDs, workspace.Object.ResourceId)
	}

	if len(workspaceIDs) == 0 {
		utils.LogWarn(errors.New("no workspaces found"))
		c.AbortWithStatusJSON(http.StatusUnauthorized, utils.ErrorResponse{Error: "Missing permission"})
		return
	}
	c.Set(utils.KeyInventoryWorkspaces, workspaceIDs)
}

func Kessel() gin.HandlerFunc {
	return hasPermissionKessel
}
