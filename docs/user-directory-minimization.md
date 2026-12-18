# User directory data minimization (Issue #30 finding 07)

## Changes in this remediation

- `GET /api/admin/user/list` now returns `model.UserDTOList`: each row is
  projected through `model.NewUserDTO` and carries only `id`, `username`,
  `nickname`, `group_id`, `is_admin`, `status`, and timestamps. Contact
  details (`email`, `avatar`) and the internal `remark` stay out of the
  directory listing.
- `POST /api/admin/user/groupUsers` previously lived in the
  non-admin-privileged route group, so any authenticated user could dump the
  full group and user directory (complete `model.User` rows, including
  emails). It is now registered under `AdminPrivilege()`, and its user
  projection is the same minimal DTO.
- `GET /api/admin/user/detail/:id` keeps the full record (admin-only)
  because the edit form needs `email`/`remark`; the password hash was and
  remains excluded from JSON (`json:"-"`).
- Regression tests: `TestUserListProjectsMinimalDTO` (service),
  `TestUserBindGroupUsersRequiresAdmin` and
  `TestUserBindGroupUsersAllowsAdminWithMinimalFields` (router).

## Organizational isolation status

The product currently has no per-group administrator model: `IsAdmin` is a
global flag (`AdminRouteNames = ["*"]`), and groups (`model.Group`, default
vs. share type) organize address books and devices, not administrative
scope. There is therefore no organizational isolation policy to enforce on
the user directory today; access control is the global `AdminPrivilege`
gate plus audit logging.

If deployments require true organizational isolation (administrators scoped
to their own user group, directory access limited by group membership and
share permissions), that needs a new role model — for example a
`group_id`-scoped admin flag or an admin-group assignment table — plus
middleware that filters `List`/`Detail`/`Create`/`Update`/`Delete` by the
caller's group. That is a feature change beyond data minimization and is
recommended as a separate, reviewed change.