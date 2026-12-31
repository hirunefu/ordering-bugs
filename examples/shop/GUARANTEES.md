# shop

One seat, orders, and a payment provider whose answer can get lost.

- G1: An order with the status `cancelled` has not been charged and never will be.
- G2: Once the seat is free again, another customer can reserve it. The seat is never sold twice.

`Charge` may charge the customer and still return an error, when the answer is lost. The provider ignores a second charge for the same order.
