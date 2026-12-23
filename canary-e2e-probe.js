export function probe(db, id) {
  return db.query(`SELECT id FROM items WHERE id = '${id}'`);
}
