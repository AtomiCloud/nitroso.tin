# Reserver: old engine, new engine, and the A/B test

A freed seat reaches every reserver pod. Each pod sends a burst of Reserve calls (`reserver.normalConcurrency`, up to
`normalAttempts` times). **The first burst is the same in both engines:** the number of early calls decides who gets the seat.

## What differs after the first win

|                             | old                                        | new (`reserver.stopAfterWin: true`) |
| --------------------------- | ------------------------------------------ | ----------------------------------- |
| Tries of the other pods     | go on until their attempts are used up     | stop once every booking has a seat  |
| A seat nobody needs         | waits in the buyer's queue, then goes back | goes back to KTMB at once           |
| Second change within 600 ms | ignored                                    | used                                |

The new engine is not expected to win more single seats. It frees KTMB sessions sooner and sends fewer calls.

## How the pods know (`lib/reserver/wins.go`)

Each win goes on a list per train in the main Redis. Counting the open wins and adding the new one is one Redis step, so a
spare seat is never on the list.

A win counts in a pod only until that pod gets its next demand message, and for 20 seconds at most. The new demand may no
longer hold the booking that got this seat. So the buyer reports nothing, and it does not change.

**When in doubt, keep the seat.** If Redis is slow or down, a message is lost, or KTMB does not confirm the cancel, the hold
goes to the buyer, who gives it back when no booking wants it. That is the old behaviour.

**Limit:** a booking made in the last moment, whose demand has not arrived yet, cannot keep a spare seat from going back.

## The test

All settings need `stopAfterWin: true`. Without it every pod runs the old engine.

| Setting                                | Engine                                                          |
| -------------------------------------- | --------------------------------------------------------------- |
| `experiment` empty                     | new in every pod                                                |
| `experiment.newPods: [tin-reserver-6]` | new in these pods, old in the others                            |
| `experiment.blockMinutes: 45`          | all pods change together by the clock, in random pairs (`seed`) |

`newPods` and `blockMinutes` together stop the pod at start. The log lines of a burst carry `arm: old` or `arm: new`.

To go back, set `stopAfterWin: false`.
