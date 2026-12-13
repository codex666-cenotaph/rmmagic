// On narrow screens every data table renders as a stack of cards: one card
// per row, each value preceded by its column name (styles.css, "Tables on
// phones"). CSS cannot read a cell's header, so this labels each body cell
// with the text of its column header in data-label, and keeps doing so as
// tables render and re-render.

const TABLES = "table.data, table.data-table";

function labelTable(table: HTMLTableElement) {
  const head = table.tHead?.rows[0];
  if (!head) return;
  const names: string[] = [];
  for (const th of Array.from(head.cells)) {
    const name = (th.textContent ?? "").trim();
    for (let i = 0; i < th.colSpan; i++) names.push(name);
  }
  for (const body of Array.from(table.tBodies)) {
    for (const row of Array.from(body.rows)) {
      let col = 0;
      for (const cell of Array.from(row.cells)) {
        // A cell spanning several columns (a detail row, an empty-state
        // message) belongs to none of them.
        const name = cell.colSpan === 1 ? names[col] : "";
        if (name) {
          if (cell.getAttribute("data-label") !== name) cell.setAttribute("data-label", name);
        } else if (cell.hasAttribute("data-label")) {
          cell.removeAttribute("data-label");
        }
        col += cell.colSpan;
      }
    }
  }
}

function labelAll(root: ParentNode) {
  root.querySelectorAll<HTMLTableElement>(TABLES).forEach(labelTable);
}

// watchTableLabels labels every data table under root now and after each
// DOM change (batched per animation frame); it returns the stop function.
export function watchTableLabels(root: HTMLElement): () => void {
  labelAll(root);
  let frame = 0;
  const obs = new MutationObserver(() => {
    if (frame) return;
    frame = requestAnimationFrame(() => {
      frame = 0;
      labelAll(root);
    });
  });
  obs.observe(root, { subtree: true, childList: true, characterData: true });
  return () => {
    obs.disconnect();
    if (frame) cancelAnimationFrame(frame);
  };
}
