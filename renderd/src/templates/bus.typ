#import "styling.typ": *
#import "ui-component.typ": *
#let data = __DATA__

#let route-columns = calc.min(2, data.tables.len())
#let column-width = 300pt
#let gap = 18pt
#let route-table(t) = block(width: column-width, {
  // Keep an estimate such as 约13:20 together in a four-stop row.
  set text(cjk-latin-spacing: none)
  plain-table(t, bus: true)
})

#card-sheet(width: column-width * route-columns + gap * (route-columns - 1), margin: 24pt, {
  card-header(data.title, subtitle: if data.next_time == none { none } else {
    stack(spacing: 7pt,
      text(size: 11pt, fill: muted, "下一班 " + data.next_time),
      text(size: 11pt, fill: accent, data.next_wait))
  })
  v(18pt)
  // Keep each date's route pairs together after an unmatched route or status.
  let rows = ()
  for t in data.tables {
    if rows.len() == 0 or t.start_row or rows.last().len() == route-columns {
      rows.push(())
    }
    rows.last().push(t)
  }
  // Share the height of both labels, including wrapped service notes.
  // The two timetables still contain independent lists of departures.
  stack(dir: ttb, spacing: gap, ..rows.map(row => grid(
    columns: (column-width,) * row.len(), column-gutter: gap, align: top,
    ..row.map(t => if t.label == "" { [] } else { section-label(t.label) }),
    ..row.map(route-table),
  )))
  if data.tables.any(t => t.rows.any(row => row.cells.any(cell => cell == ""))) {
    v(12pt)
    caption-text("— 即停")
  }
  card-footer(data.footer)
})
