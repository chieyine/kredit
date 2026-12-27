package db

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"
)

type tenantContextKey struct{}

type TenantContext struct {
	UserID         string
	OrganizationID string
}

// WithTenantContext carries identity that has already been authenticated and
// authorized by the HTTP or worker boundary. Repository code may use this
// identity to establish transaction-local PostgreSQL RLS settings; it must not
// derive tenant identity from the row the caller is trying to access.
func WithTenantContext(ctx context.Context, userID, organizationID string) context.Context {
	return context.WithValue(ctx, tenantContextKey{}, TenantContext{
		UserID:         strings.TrimSpace(userID),
		OrganizationID: strings.TrimSpace(organizationID),
	})
}

func TenantFromContext(ctx context.Context) (TenantContext, bool) {
	if ctx == nil {
		return TenantContext{}, false
	}
	identity, ok := ctx.Value(tenantContextKey{}).(TenantContext)
	if !ok {
		return TenantContext{}, false
	}
	identity.UserID = strings.TrimSpace(identity.UserID)
	identity.OrganizationID = strings.TrimSpace(identity.OrganizationID)
	if identity.UserID == "" && identity.OrganizationID == "" {
		return TenantContext{}, false
	}
	return identity, true
}

// WithOrganizationContext changes the selected business without discarding the
// authenticated actor. Background callers retain an empty actor explicitly.
func WithOrganizationContext(ctx context.Context, organizationID string) context.Context {
	identity, _ := TenantFromContext(ctx)
	return WithTenantContext(ctx, identity.UserID, organizationID)
}

// SwapScope runs the following statements of a transaction as another user and
// business until restore is called. The caller must already have authorized
// that identity. After an error the transaction can only be rolled back, so
// restore is needed only on the successful path.
func SwapScope(ctx context.Context, tx pgx.Tx, userID, organizationID string) (restore func() error, err error) {
	set := func(user, organization string) error {
		_, err := tx.Exec(ctx, `SELECT set_config('app.current_user_id',$1,true),set_config('app.current_organization_id',$2,true)`, user, organization)
		return err
	}
	var user, organization string
	if err := tx.QueryRow(ctx, `SELECT COALESCE(current_setting('app.current_user_id',true),''),COALESCE(current_setting('app.current_organization_id',true),'')`).Scan(&user, &organization); err != nil {
		return nil, err
	}
	if err := set(userID, organizationID); err != nil {
		return nil, err
	}
	return func() error { return set(user, organization) }, nil
}
