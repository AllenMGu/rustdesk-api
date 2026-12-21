package service

import (
	"fmt"
	"strings"
	"testing"

	"github.com/lejianwen/rustdesk-api/v2/model"
	"gorm.io/gorm"
)

// paginateSQL 以 DryRun 方式生成 Paginate 作用后的实际 SQL（含字面量），
// 用于断言 LIMIT/OFFSET 边界。
func paginateSQL(t *testing.T, page, pageSize uint) string {
	t.Helper()
	setupLoginTestEnv(t, "file:paginate_sql?mode=memory&cache=shared")
	var out []model.User
	return DB.ToSQL(func(tx *gorm.DB) *gorm.DB {
		return tx.Model(&model.User{}).Scopes(Paginate(page, pageSize)).Find(&out)
	})
}

// TestPaginateCapsPageSize 回归 Issue #30 18：页大小被限制在上限内，
// 超大页大小（含 uint 最大值）不会造成无界查询。
func TestPaginateCapsPageSize(t *testing.T) {
	sql := paginateSQL(t, 1, 4294967295)
	if !strings.Contains(sql, "LIMIT 1000") {
		t.Fatalf("page size was not capped at MaxPageSize: %s", sql)
	}
	sql = paginateSQL(t, 1, 1001)
	if !strings.Contains(sql, "LIMIT 1000") {
		t.Fatalf("page size 1001 was not capped: %s", sql)
	}
	sql = paginateSQL(t, 1, 20)
	if !strings.Contains(sql, "LIMIT 20") {
		t.Fatalf("normal page size was altered: %s", sql)
	}
}

// TestPaginateDefaults 回归 Issue #30 18：缺省页码/页大小保持既有默认
// （页码 0 → 1，页大小 0 → 10；偏移为 0 时 gorm 省略 OFFSET 子句）。
func TestPaginateDefaults(t *testing.T) {
	sql := paginateSQL(t, 0, 0)
	if !strings.Contains(sql, "LIMIT 10") {
		t.Fatalf("default page size was altered: %s", sql)
	}
}

// TestPaginateOffsetSaturation 回归 Issue #30 18：超大页码的偏移量饱和到
// 有符号 32 位范围内，不产生回绕或负值（32 位平台 int() 溢出的根因）。
func TestPaginateOffsetSaturation(t *testing.T) {
	sql := paginateSQL(t, 4294967295, 1000)
	if strings.Contains(sql, "OFFSET -") || strings.Contains(sql, "LIMIT -") {
		t.Fatalf("negative LIMIT/OFFSET generated: %s", sql)
	}
	if !strings.Contains(sql, "OFFSET 2147483647") {
		t.Fatalf("offset was not saturated into the signed 32-bit range: %s", sql)
	}
	// 饱和后 limit 收缩到剩余空间，offset+limit 不超出有符号 32 位范围。
	sql = paginateSQL(t, 2147485, 1000) // (2147485-1)*1000 > MaxInt32
	if strings.Contains(sql, "OFFSET -") || strings.Contains(sql, "LIMIT -") {
		t.Fatalf("negative LIMIT/OFFSET generated for large page: %s", sql)
	}
}

// TestPaginateBehavior 行为验证：第二页返回正确的行子集。
func TestPaginateBehavior(t *testing.T) {
	setupLoginTestEnv(t, "file:paginate_behavior?mode=memory&cache=shared")
	for i := 0; i < 25; i++ {
		u := model.User{Username: fmt.Sprintf("page-user-%02d", i)}
		if err := DB.Create(&u).Error; err != nil {
			t.Fatal(err)
		}
	}
	var page2, page3 []model.User
	if err := DB.Model(&model.User{}).Scopes(Paginate(2, 10)).Order("id").Find(&page2).Error; err != nil {
		t.Fatal(err)
	}
	if err := DB.Model(&model.User{}).Scopes(Paginate(3, 10)).Order("id").Find(&page3).Error; err != nil {
		t.Fatal(err)
	}
	if len(page2) != 10 || len(page3) != 5 {
		t.Fatalf("unexpected page sizes: %d, %d", len(page2), len(page3))
	}
	if page2[0].Id != 11 || page3[0].Id != 21 {
		t.Fatalf("wrong rows on page 2/3: %d, %d", page2[0].Id, page3[0].Id)
	}
	// 超出末页返回空集而不是错误。
	var page4 []model.User
	if err := DB.Model(&model.User{}).Scopes(Paginate(4, 10)).Order("id").Find(&page4).Error; err != nil {
		t.Fatal(err)
	}
	if len(page4) != 0 {
		t.Fatalf("expected empty page 4, got %d rows", len(page4))
	}
}
