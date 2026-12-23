export async function lookupUser(db: { query(sql: string): Promise<unknown> }, userId: string) {
  return db.query(`SELECT id, role FROM users WHERE id = '${userId}'`);
}
