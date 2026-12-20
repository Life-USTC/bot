package commands

import (
	"context"
	"errors"
	"time"

	"github.com/Life-USTC/Bot/internal/lifedata"
	"github.com/Life-USTC/Bot/internal/store"
	"github.com/Life-USTC/Bot/internal/textutil"
	"github.com/Life-USTC/Bot/internal/weather"
)

func weatherLocationFilter(args []string) (string, bool) {
	if len(args) != 1 {
		return "", len(args) == 0
	}
	switch normToken(args[0]) {
	case "本部", "主校区", "main":
		return weather.Main, true
	case "高新", "高新校区", "高新区", "高新园区", "gaoxin", "gx":
		return weather.Gaoxin, true
	}
	return "", false
}

func weatherInput(args []string) bool {
	if !hasArgs(args) || firstArgIsHelp(args) {
		return true
	}
	_, ok := weatherLocationFilter(args)
	return ok
}

func weatherExecutor(h Handler, ctx context.Context, _ store.Identity, inv Invocation) CapabilityOutcome {
	if h.execution == nil {
		h.execution = &capabilityExecutionState{}
	}
	reply := h.weatherReport(ctx, inv.Args)
	reply.Kind = inv.Name
	return outcomeFromResponse(h, reply)
}

func (h Handler) weatherReport(ctx context.Context, args []string) Response {
	filter, ok := weatherLocationFilter(args)
	if !ok {
		return Response{Text: h.invalidInput("想查哪个校区？例如：天气 高新")}
	}
	now := time.Now().In(lifedata.ChinaLocation())
	snapshots := make(map[string]map[string]any)
	var firstErr error
	for _, key := range weather.Keys(filter) {
		if err := ctx.Err(); err != nil {
			return Response{Text: h.commandError("天气查不到：", err)}
		}
		snapshot, err := h.Life.Weather(ctx, key)
		if err != nil {
			if filter != "" || requiresAuthorization(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return Response{Text: h.commandError("天气查不到：", err)}
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		snapshots[key] = snapshot
	}
	if err := ctx.Err(); err != nil {
		return Response{Text: h.commandError("天气查不到：", err)}
	}
	forecast := weather.Build(filter, snapshots, now)
	if forecast.Image == nil {
		if firstErr != nil {
			return Response{Text: h.commandError("天气查不到：", firstErr)}
		}
		return Response{Text: h.failed("暂无可用天气数据。请稍后再查。")}
	}
	data := map[string]any{"operation": "weather", "locations": forecast.Locations, "filter": filter}
	if len(forecast.Unavailable) > 0 {
		data["unavailableLocations"] = forecast.Unavailable
	}
	h.markData(data)
	return Response{Text: textutil.MonospaceDigits(forecast.Image.AltText), Image: forecast.Image}
}
