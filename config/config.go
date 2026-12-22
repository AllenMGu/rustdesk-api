package config

import (
	"fmt"
	"strings"
	"time"

	"github.com/lejianwen/rustdesk-api/v2/utils"
	"github.com/spf13/viper"
)

const (
	DebugMode     = "debug"
	ReleaseMode   = "release"
	DefaultConfig = "conf/config.yaml"
)

type App struct {
	WebClient        int           `mapstructure:"web-client"`
	Register         bool          `mapstructure:"register"`
	RegisterStatus   int           `mapstructure:"register-status"`
	ShowSwagger      int           `mapstructure:"show-swagger"`
	TokenExpire      time.Duration `mapstructure:"token-expire"`
	WebSso           bool          `mapstructure:"web-sso"`
	DisablePwdLogin  bool          `mapstructure:"disable-pwd-login"`
	CaptchaThreshold int           `mapstructure:"captcha-threshold"`
	BanThreshold     int           `mapstructure:"ban-threshold"`
	// AccountFailThreshold 同一 (IP, 用户名) 在限流窗口内登录失败达到该次数后临时阻断。
	// 小于0表示禁用，0(缺省)使用默认值 10
	AccountFailThreshold int `mapstructure:"account-fail-threshold"`
	// AccountBanDuration 账号级阻断的基础时长，连续触发时指数递增（上限60分钟）。为0使用默认值5m
	AccountBanDuration    time.Duration `mapstructure:"account-ban-duration"`
	LoginRequestsPerIP    int           `mapstructure:"login-requests-per-ip"`
	UsernameFailThreshold int           `mapstructure:"username-fail-threshold"`
	AuthConcurrency       int           `mapstructure:"auth-concurrency"`
}
type Admin struct {
	Title           string `mapstructure:"title"`
	Hello           string `mapstructure:"hello"`
	HelloFile       string `mapstructure:"hello-file"`
	IdServerPort    int    `mapstructure:"id-server-port"`
	RelayServerPort int    `mapstructure:"relay-server-port"`
}
type Config struct {
	Lang       string `mapstructure:"lang"`
	App        App
	Admin      Admin
	Gorm       Gorm
	Mysql      Mysql
	Postgresql Postgresql
	Gin        Gin
	Logger     Logger
	Redis      Redis
	Cache      Cache
	Oss        Oss
	Jwt        Jwt
	Rustdesk   Rustdesk
	Proxy      Proxy
	Ldap       Ldap
	Telemetry  Telemetry
}

// DefaultSessionExpiry 是会话生命周期的缺省值（七天），与历史行为一致。
const DefaultSessionExpiry = 7 * 24 * time.Hour

// SessionExpiry 是会话生命周期的唯一来源（Issue #30 finding 16）：
// app.token-expire 同时决定数据库会话过期时间与 JWT 签名过期时间，二者
// 不允许再各自配置出不同值。jwt.expire-duration 仅作为只配置了它的旧
// 配置的兼容回退；两者都缺省时使用 DefaultSessionExpiry。
func (c *Config) SessionExpiry() time.Duration {
	if c.App.TokenExpire > 0 {
		return c.App.TokenExpire
	}
	if c.Jwt.ExpireDuration > 0 {
		return c.Jwt.ExpireDuration
	}
	return DefaultSessionExpiry
}

func (a *Admin) Init() {
	if a.IdServerPort == 0 {
		a.IdServerPort = DefaultIdServerPort
	}
	if a.RelayServerPort == 0 {
		a.RelayServerPort = DefaultRelayServerPort
	}
}

// Init 初始化配置
func Init(rowVal *Config, path string) *viper.Viper {
	if path == "" {
		path = DefaultConfig
	}
	v := viper.GetViper()
	v.AutomaticEnv()
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_", "-", "_"))
	v.SetEnvPrefix("RUSTDESK_API")
	v.SetDefault("telemetry.sysinfo-per-ip", DefaultSysInfoPerIP)
	v.SetDefault("telemetry.sysinfo-registration-per-ip", DefaultSysInfoRegistrationPerIP)
	v.SetDefault("telemetry.sysinfo-per-device", DefaultSysInfoPerDevice)
	v.SetDefault("telemetry.audit-per-ip", DefaultAuditPerIP)
	v.SetDefault("telemetry.audit-per-device", DefaultAuditPerDevice)
	v.SetDefault("app.login-requests-per-ip", utils.DefaultLoginRequestsPerIP)
	v.SetDefault("app.username-fail-threshold", utils.DefaultUsernameFailThreshold)
	v.SetDefault("app.auth-concurrency", utils.DefaultAuthConcurrency)
	v.SetConfigFile(path)
	v.SetConfigType("yaml")
	err := v.ReadInConfig()
	if err != nil {
		panic(fmt.Errorf("Fatal error config file: %s \n", err))
	}
	/*
		v.WatchConfig()


			//监听配置修改没什么必要
			v.OnConfigChange(func(e fsnotify.Event) {
				//配置文件修改监听
				fmt.Println("config file changed:", e.Name)
				if err2 := v.Unmarshal(rowVal); err2 != nil {
					fmt.Println(err2)
				}
				rowVal.Rustdesk.LoadKeyFile()
				rowVal.Rustdesk.ParsePort()
			})
	*/
	if err := v.Unmarshal(rowVal); err != nil {
		panic(fmt.Errorf("Fatal error config: %s \n", err))
	}
	if !v.IsSet("ldap.emergency-local-admin") {
		// Keep one local administrator as a break-glass account when LDAP is
		// unavailable. LDAP failures never fall back to ordinary local users.
		rowVal.Ldap.EmergencyLocalAdmin = true
	}
	rowVal.Rustdesk.LoadKeyFile()
	rowVal.Admin.Init()
	return v
}

// ReadEnv 读取环境变量
func ReadEnv(rowVal interface{}) *viper.Viper {
	v := viper.New()
	v.AutomaticEnv()
	if err := v.Unmarshal(rowVal); err != nil {
		fmt.Println(err)
	}
	return v
}
