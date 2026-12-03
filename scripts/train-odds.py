#!/usr/bin/env python3
"""Fit and evaluate a map-win model from the bot's prematch JSONL export."""

import argparse
import json
import math
import random
from collections import defaultdict
from datetime import datetime, timedelta, timezone


HORIZON = timedelta(minutes=15)
FORMATS = ("BEST_OF", "FIRST_TO", "FIXED_MAPS")
SCALES = (0.5, 0.65, 0.8, 1.0, 1.25, 1.5, 2.0)


def features(row, reverse=False):
    maps = [row["first_maps"], row["second_maps"]]
    chance, recent = row["map_chance"], row["recent_map_chance"]
    if reverse:
        chance, recent, maps = 1 - chance, 1 - recent, maps[::-1]
    return [chance, recent, *maps, FORMATS.index(row["format"]), row["size"]]


def fit(rows):
    from catboost import CatBoostClassifier

    values, labels, weights = [], [], []
    for row in rows:
        for reverse in (False, True):
            wins = (row["first"], row["second"])
            if reverse:
                wins = wins[::-1]
            for label, weight in zip((1, 0), wins):
                if weight:
                    values.append(features(row, reverse))
                    labels.append(label)
                    weights.append(weight)
    model = CatBoostClassifier(
        iterations=250, depth=4, learning_rate=0.04,
        random_seed=42, thread_count=2, verbose=False, allow_writing_files=False,
    )
    model.fit(values, labels, sample_weight=weights)
    return model


def predict(model, rows):
    forward = model.predict_proba([features(row) for row in rows])[:, 1]
    reverse = model.predict_proba([features(row, True) for row in rows])[:, 1]
    return (forward + 1 - reverse) / 2


def score_distribution(row, p):
    p = max(0.0001, min(0.9999, p))
    size = row["size"]
    if row["format"] == "FIXED_MAPS":
        return {
            (a, size - a): math.comb(size, a) * p**a * (1 - p)**(size - a)
            for a in range(size + 1)
        }
    target = size if row["format"] == "FIRST_TO" else size // 2 + 1
    distribution = {}
    for other in range(target):
        orders = math.comb(target + other - 1, other)
        distribution[target, other] = orders * p**target * (1 - p)**other
        distribution[other, target] = orders * (1 - p)**target * p**other
    return distribution


def calibrated(p, scale):
    p = max(0.0001, min(0.9999, p))
    return 1 / (1 + math.exp(-scale * math.log(p / (1 - p))))


def outcome(score):
    first, second = score
    return (first > second) - (first < second)


def metrics(cases):
    if not cases:
        return {"matches": 0}
    loss, brier = 0.0, 0.0
    bins = [{"count": 0, "probability": 0.0, "wins": 0} for _ in range(10)]
    for final, distribution in cases:
        loss -= math.log(distribution[final])
        outcomes = {key: 0.0 for key in (-1, 0, 1)}
        for score, probability in distribution.items():
            outcomes[outcome(score)] += probability
        actual = outcome(final)
        brier += sum((probability - (key == actual))**2 for key, probability in outcomes.items())
        chance = outcomes[1]
        bucket = bins[min(9, int(chance * 10))]
        bucket["count"] += 1
        bucket["probability"] += chance
        bucket["wins"] += actual == 1
    calibration = sum(abs(bucket["probability"] - bucket["wins"]) for bucket in bins)
    n = len(cases)
    return {
        "matches": n, "exact_score_log_loss": loss / n,
        "outcome_brier": brier / n, "first_win_calibration_error": calibration / n,
    }


def cases(rows, predictions):
    return [
        ((row["first"], row["second"]), score_distribution(row, p))
        for row, p in zip(rows, predictions, strict=True)
    ]


def market_distribution(distribution, prices):
    implied = {}
    for first, second in distribution:
        cents = prices.get(f"{first}:{second}", 0)
        if cents <= 100:
            return None
        implied[first, second] = 100 / cents
    total = sum(implied.values())
    return {score: p / total for score, p in implied.items()}


def paired_loss_interval(rows, candidate, reference):
    by_day = defaultdict(list)
    for row, (final, estimated), (_, baseline) in zip(rows, candidate, reference, strict=True):
        by_day[date(row["starts_at"]).date()].append(math.log(baseline[final]) - math.log(estimated[final]))
    clusters = [(sum(by_day[day]), len(by_day[day])) for day in sorted(by_day)]
    if not clusters:
        return {"days": 0}
    total, count = map(sum, zip(*clusters))
    report = {"days": len(clusters), "candidate_minus_reference": total / count}
    if len(clusters) < 2:
        return report
    rng = random.Random(42)
    estimates = []
    for _ in range(2000):
        sample = rng.choices(clusters, k=len(clusters))
        delta, n = map(sum, zip(*sample))
        estimates.append(delta / n)
    estimates.sort()
    report["bootstrap_95_percent_interval"] = [estimates[49], estimates[1949]]
    return report


def market_comparison(matched):
    rows = [row for row, _, _, _ in matched]
    candidate = [estimated for _, estimated, _, _ in matched]
    baseline = [reference for _, _, reference, _ in matched]
    market = [priced for _, _, _, priced in matched]
    return {
        "catboost": metrics(candidate), "rating": metrics(baseline), "market": metrics(market),
        "catboost_vs_market": paired_loss_interval(rows, candidate, market),
        "rating_vs_market": paired_loss_interval(rows, baseline, market),
    }


def format_comparison(rows, candidate, baseline):
    by_format = defaultdict(list)
    for row, estimate, reference in zip(rows, candidate, baseline, strict=True):
        by_format[f"{row['format']}:{row['size']}"].append((estimate, reference))
    return {
        label: {
            "catboost": metrics([estimate for estimate, _ in paired]),
            "rating": metrics([reference for _, reference in paired]),
        }
        for label, paired in sorted(by_format.items())
    }


def date(value):
    return datetime.fromisoformat(value).astimezone(timezone.utc)


def utc_day(value):
    day = datetime.strptime(value, "%Y-%m-%d")
    return day.replace(tzinfo=timezone.utc)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("data", type=argparse.FileType(encoding="utf-8"))
    parser.add_argument("--calibrate-from", required=True, type=utc_day)
    parser.add_argument("--test-from", required=True, type=utc_day)
    parser.add_argument("--model-out", required=True, help="CatBoost .cbm output path")
    args = parser.parse_args()
    if args.calibrate_from >= args.test_from:
        parser.error("calibration must precede the test period")
    rows = [json.loads(line) for line in args.data if line.strip()]
    rows = [row for row in rows if min(row["first_maps"], row["second_maps"]) >= 10]
    train = [row for row in rows if date(row["available_at"]) < args.calibrate_from - HORIZON]
    validation = [
        row for row in rows if date(row["starts_at"]) >= args.calibrate_from
        and date(row["available_at"]) < args.test_from - HORIZON
    ]
    test = [row for row in rows if date(row["starts_at"]) >= args.test_from]
    if min(len(train), len(validation), len(test)) == 0:
        parser.error("the train, calibration and test periods each need eligible matches")

    model = fit(train)
    calibration_probs = predict(model, validation)
    scale = min(
        SCALES, key=lambda x: metrics(cases(validation, [calibrated(p, x) for p in calibration_probs]))["exact_score_log_loss"],
    )
    candidate = cases(test, [calibrated(p, scale) for p in predict(model, test)])
    baseline = cases(test, [row["map_chance"] for row in test])
    matched = []
    for row, estimated, reference in zip(test, candidate, baseline, strict=True):
        final, distribution = estimated
        prices = market_distribution(distribution, row.get("market_prices", {}))
        if prices is not None:
            matched.append((row, estimated, reference, (final, prices)))

    model.save_model(args.model_out)
    print(json.dumps({
        "model_version": "catboost-map-v2", "logit_scale": scale,
        "train_matches": len(train), "calibration_matches": len(validation),
        "holdout_starts_at": args.test_from.isoformat(),
        "forecast_horizon_minutes": int(HORIZON.total_seconds() // 60),
        "test_by_format": format_comparison(test, candidate, baseline),
        "all_test": {"catboost": metrics(candidate), "rating": metrics(baseline)},
        "paired_test": market_comparison(matched),
        "fresh_paired_test": market_comparison([record for record in matched if record[0].get("fresh_market")]),
    }, indent=2))


if __name__ == "__main__":
    main()
