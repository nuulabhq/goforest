import 'dart:convert';
import 'dart:io';

import 'package:http/http.dart' as http;

import 'dart:typed_data';

import 'package:forest_client/forest.dart';
import 'package:forest_client/forest_io.dart';
import 'package:cryptography/cryptography.dart';

void check(bool value) {
  if (!value) throw StateError('SDK check failed');
}

Future<void> main() async {
  final url = Platform.environment['FOREST_TEST_APP']!;
  final key = await AesGcm.with256bits().newSecretKey();
  final path = File('.forest-fixture');
  final vault = encryptedFileVault(path, () async => key);
  final client = ForestClient(url, vault: vault);
  Future<String> mail() => http.read(Uri.parse('$url/fixture/mail'));
  await client.signUp('alice@example.com', 'temporary-password');
  await client.verifyEmail(await mail());
  await client.forgotPassword('alice@example.com');
  await client.resetPassword(await mail(), 'replacement-password');
  await client.signIn('alice@example.com', 'replacement-password');
  await client.refresh();
  await client.registerPush('local', platform: 'android');
  await client.poll();
  final user = await client.customers.create(
    CustomerPatch(name: 'Alice', email: 'a@example.com'),
  );
  final id = user.id.toString();
  await client.customers.create(
    CustomerPatch(name: 'Bob', email: 'b@example.com'),
  );
  final order = await client.orders.create(
    OrderPatch(customerId: user.id, total: '2.75', status: 'paid'),
  );
  final page = await client.customers.list(limit: 1, cursor: '');
  check(page.hasMore && page.nextCursor != null);
  final next = await client.customers.list(limit: 1, cursor: page.nextCursor);
  check(page.items.first.id != next.items.first.id);
  check(
    (await client.customers.list(filter: const CustomerFilter(name: 'Alice')))
            .items
            .length ==
        1,
  );
  check((await client.customers.relatedOrders(id)).items.first.total == '2.75');
  check(
    (await client.orders.relatedCustomer(order.id.toString()))?.name == 'Alice',
  );
  check((await client.poll()).isNotEmpty);
  await client.poll(channels: ['books']);
  await client.poll(channels: ['books'], subscription: 'detail');
  await client.poll(channels: ['chat']);
  await client.publish('books', 'one');
  await client.publish('chat', 'two');
  check(
    (await client.poll(channels: ['chat'])).first['data']['payload'] == 'two',
  );
  check(
    (await client.poll(channels: ['books'])).first['data']['payload'] == 'one',
  );
  check(
    (await client.poll(
          channels: ['books'],
          subscription: 'detail',
        )).first['data']['payload'] ==
        'one',
  );
  check((await client.poll(channels: ['books'])).isEmpty);
  final timer = Stopwatch()..start();
  for (var i = 0; i < 25; i++) {
    await client.customers.get(id);
  }
  print('25 uncached reads: ${timer.elapsedMicroseconds / 1000} ms');
  await client.customers.get(id, maxAge: const Duration(minutes: 1));
  await client.lifecycle(online: false, active: false);
  check((await client.customers.get(id))?.name == 'Alice');
  await client.customers.enqueueUpdate(
    id,
    CustomerPatch(name: 'Updated'),
    key: 'request-1',
  );
  client.close();
  final restored = ForestClient(url, vault: vault);
  await restored.restore();
  check(restored.pending == 1);
  await restored.lifecycle(online: true, active: true);
  check((await restored.customers.get(id))?.name == 'Updated');
  await restored.customers.enqueueUpdate(
    id,
    CustomerPatch(name: 'Conflict'),
    key: 'request-1',
  );
  try {
    await restored.sync();
    throw StateError('Expected key conflict');
  } on ForestFailure catch (error) {
    check(error.status == 422);
  }
  check(restored.firstPendingKey == 'request-1');
  await restored.discard('request-1');
  check(restored.pending == 0);
  final file = Uint8List.fromList(utf8.encode('hello'));
  final upload = await restored.startUpload(
    'private',
    'a/b.txt',
    file.length,
    'text/plain',
  );
  await restored.resumeUpload(upload, file);
  check(utf8.decode(await restored.download('private', 'a/b.txt')) == 'hello');
  await restored.signedURL('private', 'a/b.txt');
  await restored.removeFile('private', 'a/b.txt');
  await restored.orders.delete(order.id.toString());
  check(await restored.orders.get(order.id.toString()) == null);
  Future<void> expectStatus(int code, Future<dynamic> operation) async {
    try {
      await operation;
      throw StateError('Expected server failure $code');
    } on ForestFailure catch (error) {
      check(error.status == code);
    }
  }

  Future<void> blocked(Future<void> operation) async {
    try {
      await operation;
    } on StateError {
      return;
    }
    throw StateError('Unexpected access to queued edits');
  }

  Future<String> fixture(String name) =>
      http.read(Uri.parse('$url/fixture/$name'));
  await restored.customers.enqueueCreate(
    CustomerPatch(name: 'Once', email: 'once@example.com'),
    key: 'lost-response',
  );
  await expectStatus(503, restored.sync());
  restored.close();
  final app = ForestClient(url, vault: vault);
  await app.restore();
  check(app.firstPendingKey == 'lost-response');
  await app.sync();
  check(
    (await app.customers.list(filter: const CustomerFilter(name: 'Once')))
            .items
            .length ==
        1,
  );
  await app.customers.get(id, maxAge: const Duration(minutes: 1));
  await app.customers.enqueueUpdate(
    id,
    CustomerPatch(name: 'Reviewed'),
    key: 'held-action',
  );
  await fixture('outage');
  await expectStatus(503, app.refresh());
  check(app.user != null && app.firstPendingKey == 'held-action');
  await fixture('expire');
  await app.refresh();
  await fixture('demote');
  await blocked(app.sync());
  check(app.reviewRequired && app.pending == 1 && app.firstPendingKey == null);
  check(app.heldKeys.isEmpty);
  await blocked(app.resumePending('held-action'));
  await app.lifecycle(online: false, active: true);
  await expectStatus(0, app.customers.get(id));
  await app.lifecycle(online: true, active: true);
  await fixture('restore');
  await app.refresh();
  await app.sync();
  check(
    (await app.customers.get(id, maxAge: const Duration(minutes: 1)))?.name ==
        'Updated',
  );
  await fixture('reject');
  await expectStatus(401, app.refresh());
  check(app.user == null);
  app.close();
  final retry = ForestClient(url, vault: vault);
  await retry.restore();
  check(retry.user == null);
  await retry.lifecycle(online: false, active: true);
  await expectStatus(0, retry.customers.get(id));
  await retry.lifecycle(online: true, active: true);
  for (final email in ['bob@example.com', 'other-shop@example.com']) {
    await retry.signIn(email, 'fixture');
    check(retry.pending == 0 && retry.firstPendingKey == null);
    await blocked(retry.discardHeld());
    await retry.sync();
    await retry.signOut();
  }
  await retry.signIn('alice@example.com', 'fixture');
  check(retry.reviewRequired);
  check(retry.heldKeys.single == 'held-action');
  await retry.sync();
  check(retry.firstPendingKey == 'held-action');
  await retry.resumePending('held-action');
  await retry.sync();
  check((await retry.customers.get(id))?.name == 'Reviewed');
  await retry.customers.enqueueUpdate(
    id,
    CustomerPatch(name: 'Discard'),
    key: 'discard-me',
  );
  await fixture('reject');
  await expectStatus(401, retry.refresh());
  await retry.signIn('alice@example.com', 'fixture');
  await retry.discardHeld();
  check(retry.pending == 0);
  await retry.signOut();
  check(!await path.exists());
  retry.close();
}
