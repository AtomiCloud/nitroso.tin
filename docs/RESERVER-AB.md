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

**Limits:**

- A booking made in the last moment, whose demand has not arrived yet, cannot keep a spare seat from going back.
- A won seat that dies without a new demand (the buyer crashes, or zinc answers with an error) counts for up to 20 seconds.
  The train gets no tries in that time, and a second win goes back.
- When a purchase fails, no backup seat waits in the queue any more.
- The pods compare their clocks. The winner's clock may be ahead only by less than the time from a win to the new demand.
  A few milliseconds are safe.

## The test

All settings need `stopAfterWin: true`. Without it every pod runs the old engine.

| Setting                                | Engine                                                          |
| -------------------------------------- | --------------------------------------------------------------- |
| `experiment` empty                     | new in every pod                                                |
| `experiment.newPods: [tin-reserver-6]` | new in these pods, old in the others                            |
| `experiment.blockMinutes: 45`          | all pods change together by the clock, in random pairs (`seed`) |

`newPods` and `blockMinutes` together stop the pod at start. The log lines of a burst carry `arm: old` or `arm: new`.

Each pod logs its engine at the start (`Reserver engine`). Check it: a typo in `newPods` leaves every pod on the old one.

**The new engine changes two things:** it stops after a win, and it sends a burst for a second change within 600 ms. Those extra
bursts have `repeat: true` in "Diff received". Count their wins apart, or the test cannot say which of the two helped.

**Before turning it on:** a call to the main Redis gets 100 ms, the connect and TLS included. Each pod logs
"Main Redis connect time" (three new connections, in ms) at its start, whatever the engine.
When it is too slow, the pod logs "going on without the list" and works like the old engine for a second. Check the node
clocks too.

To go back, set `stopAfterWin: false`.
