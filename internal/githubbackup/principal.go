package githubbackup

import (
	"context"
	"fmt"
	"regexp"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

var (
	assumedRoleARNPattern = regexp.MustCompile(`^arn:(aws|aws-us-gov|aws-cn):sts::([0-9]{12}):assumed-role/([A-Za-z0-9+=,.@_-]+)/[^/]+$`)

	principalMu     sync.Mutex
	principalCached string
)

// TrustedPrincipalARN returns the IAM principal that customer S3 roles must
// trust. An explicit configured ARN wins; otherwise the backend's own AWS
// identity is discovered once through STS and cached for the process.
func TrustedPrincipalARN(ctx context.Context, configured string) (string, error) {
	if configured != "" {
		return configured, nil
	}
	principalMu.Lock()
	defer principalMu.Unlock()
	if principalCached != "" {
		return principalCached, nil
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return "", fmt.Errorf("load AWS credentials: %w", err)
	}
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	identity, err := sts.NewFromConfig(cfg).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return "", fmt.Errorf("discover Vault Backup AWS identity: %w", err)
	}
	principalCached = principalFromCallerARN(aws.ToString(identity.Arn))
	return principalCached, nil
}

// principalFromCallerARN converts an STS assumed-role session ARN into the
// IAM role ARN usable in a trust policy. Roles with IAM paths cannot be
// recovered from the session ARN; set VAULTPULSE_AWS_PRINCIPAL_ARN for those.
func principalFromCallerARN(callerARN string) string {
	if match := assumedRoleARNPattern.FindStringSubmatch(callerARN); match != nil {
		return fmt.Sprintf("arn:%s:iam::%s:role/%s", match[1], match[2], match[3])
	}
	return callerARN
}
