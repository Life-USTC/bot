#import "styling.typ": *

#let data = __DATA__
#let margin = 24pt
#let column-gap = 28pt
// One column per location, up to two. Keep the chart coordinates fixed.
#let content-width = 277pt
#let column-count = calc.min(data.locations.len(), 2)
#let canvas-width = 2 * margin + column-count * content-width + (column-count - 1) * column-gap
#let chart-plot-bottom = 112

#let weather-sun = rgb("#f59e0b")
#let weather-cloud = rgb("#a1a1aa")
#let weather-drop = rgb("#38bdf8")
#let weather-sky = rgb("#7dd3fc")
#let weather-drop-dark = rgb("#0369a1")
#let weather-bolt = rgb("#d97706")
#let weather-hail = rgb("#64748b")
#let weather-line = rgb("#e4e4e7")
#let weather-chart-fill = weather-sun.transparentize(90%)
#let weather-bar-fill = weather-sky.transparentize(10%)


#set page(
  width: canvas-width,
  height: auto,
  margin: 0pt,
  fill: ground,
)
#set text(font: text-fonts, size: 13pt, fill: ink, lang: "zh")
#set block(spacing: 0pt)

#let placed-text(value, size: 13pt, color: ink, weight: "regular") = {
  text(size: size, fill: color, weight: weight)[#value]
}

#let glyph-dot(x, y, radius, color) = {
  place(top + left, dx: x, dy: y, circle(radius: radius, fill: color, stroke: none))
}

#let glyph-cloud(x: 0pt, y: 0pt, size: 64pt, color: weather-cloud) = {
  // Three overlapping circles plus a low rectangle match weatherDrawCloud.
  place(top + left, dx: x + size * 0.16, dy: y + size * 0.36,
    circle(radius: size * 0.20, fill: color, stroke: none))
  place(top + left, dx: x + size * 0.31, dy: y + size * 0.19,
    circle(radius: size * 0.25, fill: color, stroke: none))
  place(top + left, dx: x + size * 0.56, dy: y + size * 0.42,
    circle(radius: size * 0.16, fill: color, stroke: none))
  place(top + left, dx: x + size * 0.20, dy: y + size * 0.55,
    rect(width: size * 0.62, height: size * 0.19, fill: color, stroke: none))
}

#let glyph-sun(x: 0pt, y: 0pt, size: 64pt) = {
  let cx = x + size / 2
  let cy = y + size / 2
  place(top + left, dx: cx - size * 0.26, dy: cy - size * 0.26,
    circle(radius: size * 0.26, fill: weather-sun, stroke: none))
  // Eight short rays match the legacy glyph's radial line geometry.
  for (dx, dy) in ((0, -0.47), (0.33, -0.33), (0.47, 0), (0.33, 0.33),
                   (0, 0.47), (-0.33, 0.33), (-0.47, 0), (-0.33, -0.33)) {
    let length = calc.sqrt(dx * dx + dy * dy)
    let ux = dx / length
    let uy = dy / length
    place(top + left,
      line(
        start: (cx + ux * size * 0.36, cy + uy * size * 0.36),
        end: (cx + ux * size * 0.48, cy + uy * size * 0.48),
        stroke: size * 0.05 + weather-sun,
      )
    )
  }
}

#let glyph-drop(x, y, color: weather-drop) = {
  place(top + left, dx: x, dy: y,
    rotate(-20deg, rect(width: 3pt, height: 11pt, radius: 1.5pt, fill: color, stroke: none)))
}

#let weather-glyph(icon) = box(width: 64pt, height: 64pt)[
  #if icon == "sun" {
    glyph-sun()
  } else if icon == "cloud-sun" {
    glyph-sun(x: -6pt, y: -5pt, size: 40pt)
    glyph-cloud(x: 9pt, y: 10pt, size: 55pt)
  } else if icon == "cloud-fog" {
    glyph-cloud(y: -5pt, size: 64pt)
    place(top + left, dx: 17pt, dy: 51pt, line(length: 31pt, stroke: 3pt + weather-cloud))
    place(top + left, dx: 22pt, dy: 59pt, line(length: 21pt, stroke: 3pt + weather-cloud))
  } else if icon == "cloud-drizzle" {
    glyph-cloud(y: -5pt, size: 64pt)
    glyph-dot(20pt, 53pt, 2.5pt, weather-drop)
    glyph-dot(32pt, 53pt, 2.5pt, weather-drop)
    glyph-dot(44pt, 53pt, 2.5pt, weather-drop)
  } else if icon == "cloud-rain" {
    glyph-cloud(y: -5pt, size: 64pt)
    glyph-drop(22pt, 48pt)
    glyph-drop(34pt, 48pt)
    glyph-drop(46pt, 48pt)
  } else if icon == "cloud-snow" {
    glyph-cloud(y: -5pt, size: 64pt)
    glyph-dot(19pt, 53pt, 3pt, weather-drop)
    glyph-dot(32pt, 53pt, 3pt, weather-drop)
    glyph-dot(45pt, 53pt, 3pt, weather-drop)
  } else if icon == "cloud-hail" {
    glyph-cloud(y: -5pt, size: 64pt)
    glyph-dot(19pt, 53pt, 3pt, weather-hail)
    glyph-dot(32pt, 53pt, 3pt, weather-hail)
    glyph-dot(45pt, 53pt, 3pt, weather-hail)
  } else if icon == "cloud-lightning" {
    glyph-cloud(y: -6pt, size: 64pt)
    polygon(fill: weather-bolt, stroke: none,
      (35pt, 37pt), (28pt, 51pt), (36pt, 51pt), (29pt, 64pt),
      (43pt, 47pt), (36pt, 47pt))
  } else {
    glyph-cloud(size: 64pt)
  }
]

#let title-row(heading, extra) = grid(
  columns: (1fr, auto), column-gutter: 6pt, align: left + horizon,
  placed-text(heading, weight: "bold"), extra)

#let location-heading(location) = block(width: 100%, inset: (bottom: 12pt))[
  #grid(columns: (1fr, auto), column-gutter: 6pt, align: left + horizon,
    placed-text(if column-count == 1 { data.title + " · " + location.name } else { location.name },
      size: if column-count == 1 { 18pt } else { 16pt }, weight: "bold"),
    placed-text(location.current.observation_text, size: 10pt, color: muted))
]

#let weather-alerts(location) = {
  for alert in location.alerts {
    let parts = alert.split("\n")
    let title = parts.first()
    let prefix = if column-count == 1 { "" } else { location.name + " · " }
    let (color, bg) = if title.ends-with("（蓝色）") {
      (weather-drop-dark, rgb("#e5f4fc"))
    } else if title.ends-with("（红色）") {
      (rgb("#b91c1c"), rgb("#feecec"))
    } else {
      (rgb("#974512"), rgb("#fff3df"))
    }
    block(width: 100%, inset: 9pt, radius: 5pt, fill: bg)[
      #placed-text(prefix + title, size: 12pt, color: color, weight: "bold")
      #if parts.len() > 1 {
        v(6pt)
        block(placed-text(parts.slice(1).join(linebreak()), size: 11pt))
      }
    ]
    v(12pt)
  }
}

#let current-summary(location) = block(width: 100%, inset: (bottom: 17pt))[
  #let current = location.current
  #let available = current.temperature_text != ""
  #grid(columns: (auto, 1fr), column-gutter: 12pt, align: left + horizon,
    if available {
      grid(columns: (auto, auto), column-gutter: 8pt, align: left + horizon,
        if current.icon != "" { scale(70%, reflow: true, weather-glyph(current.icon)) },
        placed-text(current.temperature_text, size: 37pt))
    } else { placed-text("—", size: 30pt, color: muted) },
    stack(spacing: 7pt,
      placed-text(if available { current.condition_text }
        else if current.condition_text in ("", "未知") { "气温暂无数据" }
        else { current.condition_text + " · 气温暂无数据" }, weight: "bold"),
      if current.has_range {
        placed-text("最高 " + current.high_text + " · 最低 " + current.low_text, size: 10.5pt, color: muted)
      }))
  #let stats = (
    current.feels_like_text,
    if current.humidity_text != "" { "湿度 " + current.humidity_text } else { "" },
    current.wind_text,
  ).filter(s => s != "")
  #if stats.len() > 0 {
    v(8pt)
    block(placed-text(stats.join("  ·  "), size: 11pt, color: muted))
  }
]

#let centered-label(value, x, y, width: 36pt, color: muted, strong: false) = {
  let left-edge = calc.clamp(x - width / 2 / 1pt, 0, (content-width - width) / 1pt) * 1pt
  place(top + left, dx: left-edge, dy: y * 1pt,
    box(width: width, align(center + horizon, box(
      fill: if strong { ground } else { none }, radius: 2pt,
      inset: if strong { 1.5pt } else { 0pt },
      placed-text(value, size: if strong { 9.5pt } else { 9pt }, color: color,
        weight: if strong { "bold" } else { "regular" })))))
}

#let hourly-chart(location) = block(width: 100%)[
  #let points = location.hourly
  #if points.len() == 1 and location.hourly_note != "" {
    block(inset: (bottom: 16pt), stack(spacing: 8pt,
      placed-text("逐小时预报", weight: "bold"),
      placed-text(location.hourly_note, size: 11pt)))
  } else if points.len() > 0 {
    let has-rain = points.any(p => p.bar_height > 0)
    let has-chance = points.any(p => p.has_probability)
    // Leave the low temperature and its clock label clear of the bars.
    let axis = chart-plot-bottom + if has-rain { 34 } else { 0 }
    title-row(if points.len() == 24 { "未来 24 小时" } else { "逐小时预报" }, {
      placed-text("━ 气温", size: 9.5pt, color: weather-bolt)
      h(10pt)
      if has-rain {
        placed-text("▮ 降水概率", size: 9.5pt, color: weather-drop-dark)
      } else if not has-chance {
        placed-text("暂无降水概率", size: 9.5pt, color: muted)
      } else if points.all(p => p.has_probability) {
        placed-text("降水概率 0%", size: 9.5pt, color: weather-drop-dark)
      } else {
        placed-text("部分时段缺降水数据", size: 9.5pt, color: muted)
      }
    })
    v(8pt)
    block(width: content-width, height: (axis + 24) * 1pt)[
      #for curve in location.curves {
        let coords = curve.map(p => (p.at(0) * 1pt, p.at(1) * 1pt))
        place(top + left, polygon(fill: weather-chart-fill, stroke: none, ..coords,
          (coords.last().first(), chart-plot-bottom * 1pt),
          (coords.first().first(), chart-plot-bottom * 1pt)))
        for i in range(1, coords.len()) {
          place(top + left, line(start: coords.at(i - 1), end: coords.at(i),
            stroke: (paint: weather-sun, thickness: 1.8pt, cap: "round")))
        }
      }
      #for point in points {
        if point.bar_height > 0 {
          place(top + left,
            dx: (point.x - point.bar_width / 2) * 1pt,
            dy: (axis - point.bar_height) * 1pt,
            rect(width: point.bar_width * 1pt, height: point.bar_height * 1pt,
              fill: if point.peak { weather-drop } else { weather-bar-fill }, stroke: none))
        }
        if point.tick {
          centered-label(point.label, point.x, axis + 8)
        }
      }
      #for point in points {
        if point.low or point.high or point.isolated {
          place(top + left, dx: (point.x - 2.6) * 1pt, dy: (point.y - 2.6) * 1pt,
            circle(radius: 2.6pt, stroke: 1pt + ground, fill: weather-sun))
        }
        if point.low or point.high {
          centered-label(point.label + " " + point.temperature_text, point.x,
            point.y + (if point.high { -18 } else { 5 }), width: 78pt, color: ink, strong: true)
        }
      }
      #place(top + left, dy: axis * 1pt,
        line(length: 100%, stroke: 0.8pt + weather-line))
    ]
    if location.hourly_note != "" {
      block(inset: (top: 3pt, bottom: 4pt),
        placed-text(location.hourly_note, size: 10.5pt, color: weather-drop-dark))
    }
    v(14pt)
  }
]

#let daily-heading(location) = block(width: 100%)[
  #if location.daily.len() > 0 {
    title-row("每日预报", placed-text("最低 / 最高", size: 9.5pt, color: muted))
    v(6pt)
  }
]

#let daily-row(day) = {
  if day != none {
    grid.cell(align: left + horizon, grid(columns: (31pt, 21pt, 59pt, 30pt, 7pt, 1fr, 32pt),
      align: (left + horizon, left + horizon, left + horizon, right + horizon,
        center + horizon, left + horizon, right + horizon),
      inset: (y: 5pt),
      placed-text(day.label, size: 11.5pt),
      if day.icon != "" { scale(25%, reflow: true, weather-glyph(day.icon)) },
      placed-text(day.condition_text, size: 10.5pt, color: muted),
      placed-text(day.low_text, size: 11pt, color: muted), [],
      box(width: 100%, height: 6pt, {
        rect(width: 100%, height: 6pt, radius: 3pt, fill: weather-line, stroke: none)
        let width = calc.max(day.fill_width, 0.06)
        let start = calc.clamp(day.fill_left - (width - day.fill_width) / 2, 0, 1 - width)
        place(top + left, dx: start * 100%,
          rect(width: width * 100%, height: 6pt, radius: 3pt,
            fill: gradient.linear(weather-sky, weather-sun, angle: 0deg), stroke: none))
      }),
      placed-text(day.high_text, size: 11pt)))
  }
}

#let campus-meta(location) = block(width: 100%)[
  #if location.meta != "" {
    v(9pt)
    block(placed-text(location.meta, size: 9pt, color: muted))
  }
]

#block(inset: (left: margin, right: margin, top: 24pt, bottom: 14pt))[
  #if column-count > 1 {
    block(placed-text(data.title, size: 18pt, weight: "bold"))
    v(16pt)
  } else {
    location-heading(data.locations.first())
  }
  #for (index, pair) in data.locations.chunks(column-count).enumerate() {
    if index > 0 { v(22pt) }
    for location in pair { weather-alerts(location) }
    // Align corresponding sections and daily rows even when a label wraps.
    let count = calc.max(..pair.map(loc => loc.daily.len()))
    let rows = range(count).map(i => pair.map(loc => daily-row(loc.daily.at(i, default: none)))).flatten()
    grid(columns: (1fr,) * column-count, column-gutter: column-gap, align: left + top,
      ..if column-count == 1 { () } else { pair.map(location-heading) },
      ..pair.map(current-summary),
      ..pair.map(hourly-chart),
      ..pair.map(daily-heading),
      ..rows,
      ..pair.map(campus-meta))
  }
  #if data.notice != "" {
    v(10pt)
    block(placed-text(data.notice, size: 11pt, color: muted))
  }
]
#block(inset: (left: margin, right: margin, top: 8pt, bottom: 16pt))[
  #grid(columns: (1fr, auto), column-gutter: 24pt, align: left + bottom,
    placed-text(if column-count == 1 { data.meta.split(" · ").join(linebreak()) }
      else { data.meta }, size: 9pt, color: muted),
    align(right, {
      for (i, value) in data.footer.enumerate() {
        if i > 0 { v(7pt) }
        block(placed-text(value, size: 9pt, color: muted))
      }
    }))
]
