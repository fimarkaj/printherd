# Parts

You need one Raspberry Pi, and one USB cable for each printer. There is nothing to solder.

![The Raspberry Pi connected to four printers with USB cables, to the router and to its power supply](images/wiring.png)

## Up to four printers

The Pi has four USB ports, so four printers need no hub. This is the setup to start with.

| Part | Number | Price each | Total |
|---|---|---|---|
| [Raspberry Pi 5, 4 GB](https://www.pishop.us/product/raspberry-pi-5-4gb/) | 1 | $110.00 | $110.00 |
| [Raspberry Pi 27 W USB-C power supply](https://www.pishop.us/product/raspberry-pi-27w-usb-c-power-supply-black-us/) | 1 | $12.95 | $12.95 |
| [microSD card, 32 GB](https://www.pishop.us/product/raspberry-pi-sd-card-32gb/) | 1 | $19.95 | $19.95 |
| [USB-A to USB-B cable, 3 m (10 ft)](https://www.monoprice.com/product?p_id=5439) | 4 | $3.29 | $13.16 |
| **Total for four printers** | | | **$156.06** |
| **Total for one printer** | | | **$146.19** |

Prices from US shops in December 2026, without tax, shipping or the printers. Prices of the Raspberry Pi changed several times in 2026, so check them again.

You can save money:

- Use a Raspberry Pi that you already have. A Pi 4 is a 64-bit model with four USB ports too. No model has a recorded test with printherd yet.
- Any microSD card with 16 GB or more is big enough to start.

**How much memory?** The earlier private version of this program ran on a Pi 5 with 8 GB. It used about 16 MB while three printers were printing. Each running print also keeps a copy of its file in memory, so files of 50 MB or more add up. 4 GB is our estimate, not a measured limit.

## The USB cable

- **It must be a data cable.** Many cables can only charge.
- **Do not block the 5 V line.** Some guides for other printers say to put tape on that contact, or to use a "power blocker". The USB chip in an MK3 gets its power from the cable, so [the printer does not appear without it](https://shop.pimoroni.com/products/power-blough-r).
- Keep it as short as you can. 3 m is only an example.

An MK3 that is switched off still appears on the Pi, for the same reason. The card then asks "No answer. Is the printer switched on?".

## More than four printers

You need a USB hub with its own power supply. Up to 10 printers on one Pi is a design target. **No hub has been tested, and nobody has run more than four printers on one Pi with this program.** Test every printer you add.

Another way is a second Pi with printherd. One dashboard can show the printers of both. See "Linked Pis" in [DESIGN.md](DESIGN.md#linked-pis).

## Not needed

- A case. It only protects the Pi.
- A screen, keyboard or mouse for the Pi.
- A camera. printherd does not use one.
