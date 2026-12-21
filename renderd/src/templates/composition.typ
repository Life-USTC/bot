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
#let stages(rows, timeline) = {
  for (i, row) in rows.enumerate() {
    if i > 0 { v(6pt) }
    block(width: 100%, inset: 9pt, radius: 5pt, fill: if timeline { table-stripe-b } else { table-highlight })[
      #grid(columns: (if timeline { 78pt } else { 23pt }, 1fr), column-gutter: 9pt,
        if timeline { text(fill: accent, weight: "bold", row.first()) }
        else { circle(radius: 11pt, fill: accent, inset: 0pt, align(center + horizon, text(size: 12pt, fill: white, str(i + 1)))) },
        if timeline { row.last() } else {
          text(weight: "bold", row.first())
          v(4pt)
          text(size: 12pt, fill: rgb("#475569"), row.last())
        })
    ]
  }
}
#let bars(rows, largest) = {
  for (i, row) in rows.enumerate() {
    if i > 0 { v(12pt) }
    grid(columns: (1fr, auto), column-gutter: 8pt, row.first(),
      text(fill: accent, weight: "bold", row.at(1)))
    v(4pt)
    block(width: 100%, height: 8pt, fill: table-header, radius: 2pt,
      if row.last() > 0 {
        block(width: row.last() / largest * 100%, height: 8pt, fill: accent, radius: 2pt)
      })
  }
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
