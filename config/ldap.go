package config

import "time"

type LdapUser struct {
	BaseDn          string `mapstructure:"base-dn"`           // The base DN of the user for searching
	EnableAttr      string `mapstructure:"enable-attr"`       // The attribute name of the user for enabling, in AD it is "userAccountControl", empty means no enable attribute, all users are enabled
	EnableAttrValue string `mapstructure:"enable-attr-value"` // The value of the enable attribute when the user is enabled. If you are using AD, just leave it random str, it will be ignored.
	Filter          string `mapstructure:"filter"`
	Username        string `mapstructure:"username"`
	Email           string `mapstructure:"email"`
	FirstName       string `mapstructure:"first-name"`
	LastName        string `mapstructure:"last-name"`
	Sync            bool   `mapstructure:"sync"`        // Will sync the user's information to the internal database
	AdminGroup      string `mapstructure:"admin-group"` // Which group is the admin group
	AllowGroup      string `mapstructure:"allow-group"` // Which group is allowed to login
}

// type LdapGroup struct {
// 	BaseDn 		string            `mapstructure:"base-dn"` // The base DN of the group for searching
// 	Name        string            `mapstructure:"name"`    // The attribute name of the group
// 	Filter      string            `mapstructure:"filter"`
// 	Admin       string            `mapstructure:"admin"`   // Which group is the admin group
// 	Member      string            `mapstructure:"member"`  // How to get the member of the group: member, uniqueMember, or memberOf (default: member)
// 	Mode        string            `mapstructure:"mode"`
// 	Map         map[string]string `mapstructure:"map"`     // If mode is "map", map the LDAP group to the internal group
// }

type Ldap struct {
	Enable    bool   `mapstructure:"enable"`
	Url       string `mapstructure:"url"`
	TlsCaFile string `mapstructure:"tls-ca-file"`
	// TlsVerify is the optional certificate-verification setting (Issue #30
	// finding 09). nil means "not configured" and defaults to verifying when
	// ldaps:// is used; an explicit false remains available as a compatibility
	// opt-out for self-signed or test directories. TLS usage itself stays
	// optional and is selected by the URL scheme.
	TlsVerify                *bool         `mapstructure:"tls-verify"`
	BaseDn                   string        `mapstructure:"base-dn"`
	BindDn                   string        `mapstructure:"bind-dn"`
	BindPassword             string        `mapstructure:"bind-password"`
	ConnectTimeout           time.Duration `mapstructure:"connect-timeout"`
	OperationTimeout         time.Duration `mapstructure:"operation-timeout"`
	NestedGroups             bool          `mapstructure:"nested-groups"`
	EmergencyLocalAdmin      bool          `mapstructure:"emergency-local-admin"`
	EmergencyLocalAdminUsers []string      `mapstructure:"emergency-local-admin-users"`
	User                     LdapUser      `mapstructure:"user"`
	// Group        LdapGroup `mapstructure:"group"`
}
