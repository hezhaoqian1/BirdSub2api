// SPDX-License-Identifier: MIT
pragma solidity ^0.8.24;

import {BirdDepositHub, BirdDepositReceiver} from "../src/BirdDepositHub.sol";

/// @notice Minimal Foundry VM cheatcode interface. Declared locally on purpose: the project
///         must stay free of external imports (see the remappings note in foundry.toml).
interface IVmVectors {
    struct Log {
        bytes32[] topics;
        bytes data;
        address emitter;
    }

    function prank(address msgSender) external;
    function startPrank(address msgSender) external;
    function stopPrank() external;
    function recordLogs() external;
    function getRecordedLogs() external returns (Log[] memory logs);
    function toString(address value) external pure returns (string memory);
    function toString(bytes32 value) external pure returns (string memory);
    function toString(uint256 value) external pure returns (string memory);
    function toString(bytes calldata value) external pure returns (string memory);
    function createDir(string calldata path, bool recursive) external;
    function writeFile(string calldata path, string calldata data) external;
}

/// @dev Plain bool-returning ERC-20 used only to trigger real receiver deployments.
contract VectorsMockToken {
    mapping(address => uint256) public balanceOf;

    function mint(address to, uint256 amount) external {
        balanceOf[to] += amount;
    }

    function transfer(address to, uint256 amount) external returns (bool) {
        require(balanceOf[msg.sender] >= amount, "insufficient");
        balanceOf[msg.sender] -= amount;
        balanceOf[to] += amount;
        return true;
    }
}

/// @title Create2VectorsTest
/// @notice Generates `backend/internal/cryptodeposit/testdata/create2_vectors.json` for the Go
///         backend by executing the real `BirdDepositHub`. Every value in the file is read from
///         the contract and re-checked here (salt formula, CREATE2 formula, and a real CREATE2
///         deployment at each predicted address). Never edit the JSON by hand: rerun
///         `forge test` instead. The output is deterministic, so a changed file after a rerun
///         means the contract bytecode (and therefore every deposit address) changed.
contract Create2VectorsTest {
    IVmVectors private constant vm =
        IVmVectors(address(uint160(uint256(keccak256("hevm cheat code")))));

    address private constant TREASURY = 0x1111111111111111111111111111111111111111;
    address private constant OWNER = 0x2222222222222222222222222222222222222222;
    address private constant OPERATOR = 0x3333333333333333333333333333333333333333;

    string private constant SALT_DOMAIN = "birdapi:deposit:v1:";
    string private constant OUT_DIR = "../../backend/internal/cryptodeposit/testdata";
    string private constant OUT_FILE =
        "../../backend/internal/cryptodeposit/testdata/create2_vectors.json";

    BirdDepositHub private hub;
    VectorsMockToken private token;

    function setUp() public {
        hub = new BirdDepositHub(TREASURY, OWNER);
        token = new VectorsMockToken();

        vm.startPrank(OWNER);
        hub.setOperator(OPERATOR, true);
        hub.setTokenAllowed(address(token), true);
        vm.stopPrank();
    }

    function test_WriteCreate2VectorsForGoBackend() public {
        require(hub.TREASURY() == TREASURY, "treasury mismatch");
        require(hub.owner() == OWNER, "owner mismatch");

        bytes32 initCodeHash = hub.initCodeHash();
        require(
            initCodeHash ==
                keccak256(
                    abi.encodePacked(
                        type(BirdDepositReceiver).creationCode,
                        abi.encode(TREASURY)
                    )
                ),
            "initCodeHash is not keccak256(receiver creationCode ++ abi.encode(treasury))"
        );

        uint64[8] memory indexes = [
            uint64(0),
            1,
            2,
            255,
            256,
            65536,
            4294967296,
            type(uint64).max
        ];

        string memory vectors = "";
        for (uint256 i = 0; i < indexes.length; i++) {
            vectors = string.concat(
                vectors,
                i == 0 ? "" : ",\n",
                _proveAndFormatVector(indexes[i], initCodeHash, 1_000_000 + i)
            );
        }

        string memory json = string.concat(
            "{\n",
            '  "_generated_by": "contracts/deposit-forwarder/test/Vectors.t.sol via forge test; do not edit by hand",\n',
            '  "salt_domain": "',
            SALT_DOMAIN,
            '",\n',
            '  "salt_formula": "keccak256(utf8(salt_domain) ++ uint64_big_endian(index))",\n',
            '  "address_formula": "last20bytes(keccak256(0xff ++ hub ++ salt ++ init_code_hash))",\n',
            '  "address_format": "eip55",\n'
        );
        json = string.concat(
            json,
            '  "hub": "',
            vm.toString(address(hub)),
            '",\n  "treasury": "',
            vm.toString(hub.TREASURY()),
            '",\n  "owner": "',
            vm.toString(hub.owner()),
            '",\n  "init_code_hash": "',
            vm.toString(initCodeHash),
            '",\n'
        );
        json = string.concat(
            json,
            '  "vectors": [\n',
            vectors,
            "\n  ],\n",
            '  "selectors": {\n',
            _selectorsJson(),
            "\n  },\n",
            '  "event_topics": {\n',
            _eventTopicsJson(),
            "\n  }\n}\n"
        );

        vm.createDir(OUT_DIR, true);
        vm.writeFile(OUT_FILE, json);
    }

    /// @dev Reads salt and address from the hub, re-derives both independently, then proves the
    ///      address with a real CREATE2 receiver deployment (fund -> operator sweep -> inspect).
    function _proveAndFormatVector(
        uint64 index,
        bytes32 initCodeHash,
        uint256 amount
    ) private returns (string memory) {
        bytes32 salt = hub.computeSalt(index);
        require(salt == keccak256(abi.encodePacked(SALT_DOMAIN, index)), "salt formula mismatch");

        address predicted = hub.predictDepositAddress(salt);
        require(
            predicted ==
                address(
                    uint160(
                        uint256(
                            keccak256(
                                abi.encodePacked(bytes1(0xff), address(hub), salt, initCodeHash)
                            )
                        )
                    )
                ),
            "CREATE2 formula mismatch"
        );

        _proveByRealSweep(salt, predicted, amount);

        return
            string.concat(
                '    {"index": "',
                vm.toString(uint256(index)),
                '", "salt": "',
                vm.toString(salt),
                '", "address": "',
                vm.toString(predicted),
                '"}'
            );
    }

    function _proveByRealSweep(bytes32 salt, address predicted, uint256 amount) private {
        require(predicted.code.length == 0, "receiver already deployed");
        token.mint(predicted, amount);
        uint256 treasuryBefore = token.balanceOf(TREASURY);

        vm.recordLogs();
        vm.prank(OPERATOR);
        require(hub.sweepERC20(salt, address(token)) == amount, "swept amount mismatch");
        IVmVectors.Log[] memory logs = vm.getRecordedLogs();

        require(predicted.code.length > 0, "no receiver at predicted address");
        BirdDepositReceiver receiver = BirdDepositReceiver(payable(predicted));
        require(receiver.HUB() == address(hub), "receiver HUB mismatch");
        require(receiver.TREASURY() == TREASURY, "receiver TREASURY mismatch");
        require(token.balanceOf(TREASURY) - treasuryBefore == amount, "treasury delta mismatch");
        require(token.balanceOf(predicted) == 0, "deposit address not emptied");

        // The hub emits exactly one log per sweep; check its real topics and data layout.
        require(logs.length == 1, "expected exactly one log");
        require(logs[0].emitter == address(hub), "log emitter mismatch");
        require(logs[0].topics.length == 4, "topic count mismatch");
        require(logs[0].topics[0] == BirdDepositHub.DepositSweptERC20.selector, "topic0 mismatch");
        require(logs[0].topics[1] == salt, "topic1 (salt) mismatch");
        require(
            logs[0].topics[2] == bytes32(uint256(uint160(predicted))),
            "topic2 (depositAddress) mismatch"
        );
        require(
            logs[0].topics[3] == bytes32(uint256(uint160(address(token)))),
            "topic3 (token) mismatch"
        );
        require(
            keccak256(logs[0].data) == keccak256(abi.encode(TREASURY, amount)),
            "log data mismatch"
        );
    }

    function _selectorsJson() private view returns (string memory) {
        string memory a = string.concat(
            _selector("sweepERC20(bytes32,address)", hub.sweepERC20.selector),
            ",\n",
            _selector("TREASURY()", hub.TREASURY.selector),
            ",\n",
            _selector("initCodeHash()", hub.initCodeHash.selector),
            ",\n",
            _selector("isOperator(address)", hub.isOperator.selector),
            ",\n",
            _selector("isTokenAllowed(address)", hub.isTokenAllowed.selector),
            ",\n"
        );
        string memory b = string.concat(
            _selector("paused()", hub.paused.selector),
            ",\n",
            _selector("owner()", hub.owner.selector),
            ",\n",
            _selector("predictDepositAddress(bytes32)", hub.predictDepositAddress.selector),
            ",\n",
            _selector("computeSalt(uint64)", hub.computeSalt.selector),
            ",\n",
            _selector("enforceTokenAllowlist()", hub.enforceTokenAllowlist.selector)
        );
        return string.concat(a, b);
    }

    /// @dev `actual` comes from the compiled contract; the signature string is only the JSON key
    ///      and is checked against it, so a typo here fails the test instead of leaking out.
    function _selector(string memory signature, bytes4 actual) private pure returns (string memory) {
        require(bytes4(keccak256(bytes(signature))) == actual, "selector signature mismatch");
        return string.concat('    "', signature, '": "', vm.toString(abi.encodePacked(actual)), '"');
    }

    function _eventTopicsJson() private pure returns (string memory) {
        string memory signature = "DepositSweptERC20(bytes32,address,address,address,uint256)";
        bytes32 actual = BirdDepositHub.DepositSweptERC20.selector;
        require(keccak256(bytes(signature)) == actual, "event signature mismatch");
        return string.concat('    "', signature, '": "', vm.toString(actual), '"');
    }
}
