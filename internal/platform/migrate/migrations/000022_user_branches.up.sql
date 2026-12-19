-- #11 (owner Staff invite "Branches" multi-select): a staffer may be scoped to a SET of branches,
-- not just a single home branch. home_branch_id stays the primary/default branch (GAP-12); this
-- join holds the full visibility set. A staffer with no rows here is scoped to all branches (the
-- same meaning the empty branch claim already carries on the access token).
CREATE TABLE user_branches (
    user_id    UUID NOT NULL REFERENCES users(id)    ON DELETE CASCADE,
    branch_id  UUID NOT NULL REFERENCES branches(id) ON DELETE CASCADE,
    PRIMARY KEY (user_id, branch_id)
);
CREATE INDEX idx_user_branches_branch ON user_branches (branch_id);
