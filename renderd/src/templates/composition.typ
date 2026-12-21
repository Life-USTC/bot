#import "styling.typ": *
#import "ui-component.typ": *

#let sheet = 318pt
#let heading-block(value) = block(text(size: 15pt, weight: "bold", value))
#let metric-block(value) = block(text(size: 15pt, weight: "bold", fill: accent, value))
#let note-block(value) = block(text(size: 12pt, fill: rgb("#52525b"), value))
#let equation-block(index, value) = context {
  set text(size: 17pt)
  let size = measure(text(size: 17pt, value))
  if size.width > sheet or size.height > 160pt {
    panic("formula in block " + str(index) + " too wide or tall; keep only a single short equation")
  }
  align(center, value)
}
#let data-table(n, cells) = context {
  let t = (header: cells.slice(0,n), header_emphasis: (),
    rows: cells.slice(n).chunks(n).map(row => (cells: row, highlight: false)))
  let widths = fit-column-widths(natural-column-widths(t), sheet - table-frame-width(n))
  // Keep literal identifiers legible without letting them cross cell rules.
  let wrap(i, value) = value.replace(regex("[!-~]{6,}"), m => {
    if measure(body-text(m.text)).width + cell-pad > widths.at(i) {
      m.text.clusters().chunks(4).map(part => part.join()).join("\u{200b}")
    } else { m.text }
  })
  t.header = t.header.enumerate().map(((i, v)) => wrap(i, v))
  t.rows = t.rows.map(row => (cells: row.cells.enumerate().map(((i, v)) => wrap(i, v)), highlight: false))
  plain-table(t, columns: widths)
}
#card-sheet(width: sheet, margin: 15pt, {
  set par(spacing: 0pt)
  set text(font: ("Source Han Sans CN", "Noto Sans CJK SC", "New Computer Modern Math"))
  __BLOCKS__
})
